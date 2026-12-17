package management

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"go.etcd.io/bbolt"
)

func queryAuditStore(t *testing.T, h *Handler, query string, status int) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/audit?"+query, nil)
	h.GetAuditLogs(c)
	if recorder.Code != status || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("query %q: HTTP %d, headers %v, body %s", query, recorder.Code, recorder.Header(), recorder.Body)
	}
	return recorder.Body.String()
}

func TestAuditCredentialStatusTargets(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "test-password")
	dir := t.TempDir()
	manager := coreauth.NewManager(nil, nil, nil)
	for _, index := range []string{"idx-a", "idx-b"} {
		registerAuthForLookupTest(t, manager, &coreauth.Auth{
			ID: "runtime-" + index, FileName: "shared.json", Index: index, Provider: "codex",
			Metadata: map[string]any{"access_token": "metadata-secret"},
		})
	}
	registerAuthForLookupTest(t, manager, &coreauth.Auth{
		ID: "runtime-key", FileName: "sk-private-value.json", Index: "idx-c", Provider: "codex",
	})
	if err := os.WriteFile(filepath.Join(dir, "source.json"), []byte(`{"type":"gemini-cli"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"source.json", "project-b"} {
		registerAuthForLookupTest(t, manager, pluginVirtualAuthForTest(dir, "source.json", id))
	}
	h := NewHandlerWithoutConfigFilePath(&config.Config{AuthDir: dir}, manager)
	h.SetLogDirectory(dir)
	engine := gin.New()
	engine.Use(h.Middleware())
	const v0 = "/v0/management/auth-files/status"
	const v8 = "/v8/management/credentials/status"
	engine.PATCH(v0, h.PatchAuthFileStatus)
	engine.PATCH(v8, h.PatchAuthFileStatus)
	for _, tc := range []struct {
		path, button, body string
		want               int
	}{
		{v0, "accounts.disable", `{"name":"runtime-idx-b","cpamp_physical_name":"forged.json","disabled":true}`, 200},
		{v8, "accounts.batch_enable", `{"name":"shared.json","auth_index":"idx-a","disabled":false}`, 200},
		{v0, "accounts.batch_disable", `{"name":"source.json","disabled":true}`, 200},
		{v0, "", `{"name":"runtime-key","disabled":true}`, 200},
		{v0, "accounts.enable", `{"name":"shared.json","auth_index":"unknown","disabled":false}`, 404},
		{v0, "accounts.disable", `{"name":"runtime-idx-a","disabled":true}`, 401},
	} {
		req := httptest.NewRequest(http.MethodPatch, tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-CPAMP-Audit-Button", tc.button)
		if tc.want != 401 {
			req.Header.Set("Authorization", "Bearer test-password")
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.button, rec.Code, tc.want)
		}
	}
	reader := &Handler{logDir: dir}
	raw := queryAuditStore(t, reader, "", 200)
	for _, private := range []string{dir, "runtime-", "secret", "sk-private", "forged", "test-password", "unknown"} {
		if strings.Contains(raw, private) {
			t.Error("audit leaked private or unverified data")
		}
	}
	var page struct{ Items []auditEvent }
	if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Items) != 6 {
		t.Fatalf("reading events: %v, count %d", err, len(page.Items))
	}
	for i, want := range []auditEvent{
		{}, {}, {AuthIndex: "idx-c"},
		{AuthFile: "source.json", AuthCount: 2, Button: "accounts.batch_disable"},
		{AuthFile: "shared.json", AuthIndex: "idx-a", Button: "accounts.batch_enable"},
		{AuthFile: "shared.json", AuthIndex: "idx-b", Button: "accounts.disable"},
	} {
		got := page.Items[i]
		if got.AuthFile != want.AuthFile || got.AuthIndex != want.AuthIndex || got.AuthCount != want.AuthCount ||
			(want.Button != "" && got.Button != want.Button) {
			t.Errorf("unexpected audit target or control for item %d", i)
		}
	}
	if !strings.Contains(queryAuditStore(t, reader, "q=SHARED", 200), `"total":2`) ||
		!strings.Contains(queryAuditStore(t, reader, "q=IDX-B", 200), `"total":1`) {
		t.Error("expected filters to match resolved filenames and indexes")
	}
}

func TestAuditStoreQueries(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{logDir: dir}
	if body := queryAuditStore(t, h, "", 200); !strings.Contains(body, `"items":[]`) {
		t.Fatalf("empty response: %s", body)
	}
	if _, err := os.Stat(filepath.Join(dir, "audit")); !os.IsNotExist(err) {
		t.Fatalf("reading empty logs created storage: %v", err)
	}
	for _, event := range []auditEvent{
		{Timestamp: 100, Action: "auth_denied", Method: "GET", Route: "/private", ClientIP: "192.0.2.1", Status: 401},
		{Timestamp: 200, Action: "change", Method: "PATCH", Route: "/config", ClientIP: "2001:db8::1", Status: 204},
		{Timestamp: 300, Action: "change", Method: "PATCH", Route: "/config", ClientIP: "192.0.2.2", Status: 400},
		{Timestamp: 300, Action: "export", Method: "GET", Route: "/export", ClientIP: "192.0.2.1", Status: 302},
	} {
		if err := h.appendAuditEvent(event); err != nil {
			t.Fatal(err)
		}
	}

	reader := &Handler{logDir: dir}
	for _, tc := range []struct {
		query                    string
		ids                      []uint64
		page, size, total, pages int
	}{
		{"", []uint64{4, 3, 2, 1}, 1, 10, 4, 1},
		{"q=AUTH", []uint64{1}, 1, 10, 1, 1},
		{"q=DB8", []uint64{2}, 1, 10, 1, 1},
		{"result=success", []uint64{4, 2}, 1, 10, 2, 1},
		{"result=failure", []uint64{3, 1}, 1, 10, 2, 1},
		{"q=CoNfIg&method=patch&from=200&to=300&result=failure", []uint64{3}, 1, 10, 1, 1},
		{"method=GET&from=100&to=100", []uint64{1}, 1, 10, 1, 1},
		{"method=POST", nil, 1, 10, 0, 0},
		{"page_size=2", []uint64{4, 3}, 1, 2, 4, 2},
		{"page=2&page_size=2", []uint64{2, 1}, 2, 2, 4, 2},
		{"page=99&page_size=3", []uint64{1}, 2, 3, 4, 2},
		{"method=PATCH&page_size=1&page=2", []uint64{2}, 2, 1, 2, 2},
	} {
		body := queryAuditStore(t, reader, tc.query, 200)
		var response struct {
			Items                             []auditEvent
			Page, PageSize, Total, TotalPages int
		}
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatal(err)
		}
		if response.Page != tc.page || response.PageSize != tc.size || response.Total != tc.total ||
			response.TotalPages != tc.pages || len(response.Items) != len(tc.ids) {
			t.Errorf("query %q: unexpected page: %s", tc.query, body)
			continue
		}
		for i, event := range response.Items {
			if event.ID != tc.ids[i] {
				t.Errorf("query %q: unexpected order: %s", tc.query, body)
			}
		}
	}
	for _, query := range []string{"page=0", "page_size=101", "from=-1", "to=invalid", "from=300&to=200", "method=TRACE", "result=unknown"} {
		queryAuditStore(t, reader, query, 400)
	}
}

func TestAuditStoreRetention(t *testing.T) {
	h := &Handler{logDir: t.TempDir()}
	// Seed the previous window in one transaction instead of syncing 10,000 times.
	err := h.auditTransaction(false, func(tx *bbolt.Tx) error {
		b, err := tx.CreateBucket([]byte("events"))
		if err != nil {
			return err
		}
		for id := uint64(1); id <= auditEventLimit; id++ {
			data, err := json.Marshal(auditEvent{ID: id})
			if err != nil {
				return err
			}
			if err = b.Put(binary.BigEndian.AppendUint64(nil, id), data); err != nil {
				return err
			}
		}
		return b.SetSequence(auditEventLimit)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.appendAuditEvent(auditEvent{Action: "new"}); err != nil {
		t.Fatal(err)
	}
	body := queryAuditStore(t, h, "page=10000&page_size=1", 200)
	if !strings.Contains(body, `"total":10000`) || !strings.Contains(body, `"id":2,`) {
		t.Fatalf("oldest entry was not evicted: %s", body)
	}
	body = queryAuditStore(t, h, "page_size=1", 200)
	if !strings.Contains(body, `"id":10001,`) {
		t.Fatalf("newest entry not retained: %s", body)
	}
}

func TestAuditStoreReadFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "audit"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "audit", "events.db"), []byte("invalid database"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &Handler{logDir: dir}
	if err := h.appendAuditEvent(auditEvent{}); err == nil {
		t.Fatal("expected write failure")
	}
	body := queryAuditStore(t, h, "", 500)
	if strings.Contains(body, dir) || !strings.Contains(body, "failed to read audit logs") {
		t.Fatalf("unexpected error response: %s", body)
	}
}
