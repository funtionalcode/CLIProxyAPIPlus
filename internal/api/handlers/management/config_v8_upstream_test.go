package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigV8SharedUpstreamRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	raw := "oauth: {providers: {codex: {stream-bootstrap-buffering: true, header-defaults: {user-agent: oauth-agent}}}}\n"
	if errWrite := os.WriteFile(file, []byte(raw), 0600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg, errLoad := config.LoadConfig(file)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	h := &Handler{cfg: cfg, configFilePath: file}
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	request := func(method, path, body string, want int) string {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/v8/management/config/"+path, strings.NewReader(body)))
		if response.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response.Body.String()
	}
	if got := request(http.MethodGet, "upstream/codex/stream-bootstrap-buffering", "", http.StatusOK); got != "true" {
		t.Fatalf("historical shared field was not exposed at upstream: %s", got)
	}
	if data, errRead := os.ReadFile(file); errRead != nil || config.ComputeSourceHash(data) != cfg.SourceHash {
		t.Fatal("GET rewrote the historical document")
	}
	request(http.MethodPut, "upstream/codex/stream-bootstrap-buffering", "false", http.StatusOK)
	request(http.MethodPut, "oauth/auth-auto-refresh-workers", "3", http.StatusOK)
	request(http.MethodPatch, "upstream/claude", `{"header-defaults":{"timezone":"Asia/Singapore","stabilize-device-profile":false}}`, http.StatusOK)
	loaded, errLoad := config.LoadConfig(file)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if loaded.Codex.StreamBootstrapBuffering || loaded.AuthAutoRefreshWorkers != 3 || loaded.ClaudeHeaderDefaults.Timezone != "Asia/Singapore" || loaded.ForAPIKey().ClaudeHeaderDefaults.Timezone != "Asia/Singapore" {
		t.Fatal("management write lost shared upstream values")
	}
	if loaded.CodexHeaderDefaults.UserAgent != "oauth-agent" || loaded.ForAPIKey().CodexHeaderDefaults.UserAgent != "" {
		t.Fatal("management write changed OAuth-only header scope")
	}
	before, errRead := os.ReadFile(file)
	if errRead != nil {
		t.Fatal(errRead)
	}
	request(http.MethodPut, "oauth/providers/codex/stream-bootstrap-buffering", `"invalid"`, http.StatusUnprocessableEntity)
	if after, errRead := os.ReadFile(file); errRead != nil || string(after) != string(before) {
		t.Fatal("rejected historical-path write changed the document")
	}
	request(http.MethodDelete, "upstream/claude", "", http.StatusOK)
	if got := request(http.MethodGet, "upstream/claude", "", http.StatusNotFound); got == "" {
		t.Fatal("missing subtree response was empty")
	}
	loaded, errLoad = config.LoadConfig(file)
	if errLoad != nil || loaded.ClaudeHeaderDefaults.Timezone != "" {
		t.Fatalf("deleted upstream fields did not return to defaults: %v", errLoad)
	}
}

func TestConfigV8RequestLogSelectorCapabilityAndPatch(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	raw := "port: 8317\n"
	require.NoError(t, os.WriteFile(file, []byte(raw), 0600))
	cfg, errLoad := config.LoadConfig(file)
	require.NoError(t, errLoad)
	beforeGet, errRead := os.ReadFile(file)
	require.NoError(t, errRead)
	h := &Handler{cfg: cfg, configFilePath: file}
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}

	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/v8/management/config/observability/logs", nil))
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.Contains(t, get.Body.String(), `"request-log":false`)
	assert.Contains(t, get.Body.String(), `"request-log-models":[]`)
	assert.Contains(t, get.Body.String(), `"request-log-usernames":[]`)
	assert.NotEmpty(t, get.Header().Get("ETag"))
	assert.Equal(t, "no-store", get.Header().Get("Cache-Control"))
	saved, errRead := os.ReadFile(file)
	require.NoError(t, errRead)
	assert.Equal(t, string(beforeGet), string(saved), "capability GET must not persist projected defaults")

	patch := httptest.NewRequest(http.MethodPatch, "/v8/management/config/observability/logs", strings.NewReader(`{"request-log-models":["gpt-5"],"request-log-usernames":["Ren\u00e9"]}`))
	patch.Header.Set("If-Match", get.Header().Get("ETag"))
	updated := httptest.NewRecorder()
	router.ServeHTTP(updated, patch)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	loaded, errLoad := config.LoadConfig(file)
	require.NoError(t, errLoad)
	assert.False(t, loaded.RequestLog, "omitted sibling request-log keeps its default")
	assert.Equal(t, []string{"gpt-5"}, loaded.RequestLogModels)
	assert.Equal(t, []string{"Ren\u00e9"}, loaded.RequestLogUsernames)

	stalePatch := httptest.NewRequest(http.MethodPatch, "/v8/management/config/observability/logs", strings.NewReader(`{"request-log":true}`))
	stalePatch.Header.Set("If-Match", get.Header().Get("ETag"))
	stale := httptest.NewRecorder()
	router.ServeHTTP(stale, stalePatch)
	assert.Equal(t, http.StatusPreconditionFailed, stale.Code)
}
