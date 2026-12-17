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
