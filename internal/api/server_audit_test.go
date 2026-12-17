package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestManagementAuditAcrossVersions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("port: 8317\nlogging-to-file: true\nremote-management: {secret-key: test-password}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h := management.NewHandler(cfg, path, nil)
	h.SetLocalPassword("test-password")
	h.SetLogDirectory(filepath.Join(dir, "logs"))
	s := &Server{cfg: cfg, engine: gin.New(), mgmt: h}
	s.managementRoutesEnabled.Store(true)
	s.registerManagementRoutes()
	const audit = "/v8/management/observability/logs/audit"
	request := func(method, path, body, key string, want int, button ...string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		if len(button) != 0 {
			req.Header.Set("X-CPAMP-Audit-Button", button[0])
		}
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	const key = "test-password"
	request("GET", audit, "", "invalid-secret", 401)
	request("GET", "/v0/management/config", "", key, 200)
	request("PATCH", "/v0/management/debug?name=query-secret", `{"value":true}`, key, 200)
	request("PATCH", "/v8/management/config/path-secret", "body-secret", key, 400)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer upstream.Close()
	for _, method := range []string{"GET", "POST"} {
		request("POST", "/v0/management/api-call", fmt.Sprintf(`{"method":%q,"url":%q}`, method, upstream.URL+"/private"), key, 200)
	}
	request("DELETE", "/v0/management/logs", "", key, 200)
	request("GET", audit, "", key, 200)
	raw := request("GET", audit, "", key, 200)
	for _, sensitive := range []string{key, "secret", "/private", upstream.URL} {
		if strings.Contains(raw, sensitive) {
			t.Fatal("sensitive request data in audit response")
		}
	}
	var got struct {
		Items []struct {
			Action, Route, ClientIP string
			Status                  int
		}
	}
	if err = json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	want := []struct {
		action, route string
		status        int
	}{
		{"clear_logs", "/v0/management/logs", 200},
		{"api_call", "/v0/management/api-call", 409},
		{"config", "/v8/management/config/*path", 400},
		{"config", "/v0/management/debug", 200},
		{"auth_denied", audit, 401},
	}
	if len(got.Items) != len(want) {
		t.Fatalf("unexpected audit events: %s", raw)
	}
	for i, item := range got.Items {
		if item.Action != want[i].action || item.Route != want[i].route || item.Status != want[i].status || item.ClientIP != "127.0.0.1" {
			t.Errorf("event %d = %+v, want %+v", i, item, want[i])
		}
	}
	const statusPath = "/v0/management/auth-files/status"
	for _, button := range []string{"accounts.disable", "accounts.batch_disable", "logs.clear", "header-secret"} {
		request("PATCH", statusPath, `{"name":"private-file","disabled":true}`, key, 503, button)
	}
	request("PATCH", statusPath, "", "invalid-secret", 401, "accounts.disable")
	raw = request("GET", audit+"?q=disable", "", key, 200)
	var selected struct {
		Items []struct{ Button string }
		Total int
	}
	if err = json.Unmarshal([]byte(raw), &selected); err != nil {
		t.Fatal(err)
	}
	if selected.Total != 2 || len(selected.Items) != 2 || selected.Items[0].Button != "accounts.batch_disable" || selected.Items[1].Button != "accounts.disable" {
		t.Fatalf("wrong or missing panel controls: %s", raw)
	}
	raw = request("GET", audit, "", key, 200)
	for _, invalid := range []string{"logs.clear", "header-secret", "private-file"} {
		if strings.Contains(raw, invalid) {
			t.Fatalf("stored invalid audit data: %s", invalid)
		}
	}
}
