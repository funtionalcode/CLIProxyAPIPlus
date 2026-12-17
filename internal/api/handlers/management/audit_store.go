package management

import (
	"encoding/binary"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
	"go.etcd.io/bbolt"
)

const auditEventLimit = 10000

type auditEvent struct {
	ID         uint64 `json:"id"`
	Timestamp  int64  `json:"timestamp"`
	Action     string `json:"action"`
	Button     string `json:"button,omitempty"`
	AuthFile   string `json:"authFile,omitempty"`
	AuthIndex  string `json:"authIndex,omitempty"`
	AuthCount  int    `json:"authCount,omitempty"`
	Method     string `json:"method"`
	Route      string `json:"route"`
	ClientIP   string `json:"clientIp"`
	Status     int    `json:"status"`
	DurationMS int64  `json:"durationMs"`
}

func (h *Handler) auditTransaction(readOnly bool, run func(*bbolt.Tx) error) error {
	h.auditMu.Lock()
	defer h.auditMu.Unlock()

	if h.logDir == "" {
		return errors.New("audit log directory not configured")
	}
	dir := filepath.Join(h.logDir, "audit")
	if !readOnly {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	db, err := bbolt.Open(filepath.Join(dir, "events.db"), 0o600, &bbolt.Options{
		ReadOnly: readOnly,
		Timeout:  time.Second,
	})
	if readOnly && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if readOnly {
		err = db.View(run)
	} else {
		err = db.Update(run)
	}
	return errors.Join(err, db.Close())
}

func (h *Handler) appendAuditEvent(event auditEvent) error {
	return h.auditTransaction(false, func(tx *bbolt.Tx) error {
		events, err := tx.CreateBucketIfNotExists([]byte("events"))
		if err != nil {
			return err
		}
		event.ID, err = events.NextSequence()
		if err != nil {
			return err
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if err = events.Put(binary.BigEndian.AppendUint64(nil, event.ID), data); err != nil {
			return err
		}
		// Allocate the ID, insert the new event and evict the oldest in one transaction.
		if event.ID > auditEventLimit {
			return events.Delete(binary.BigEndian.AppendUint64(nil, event.ID-auditEventLimit))
		}
		return nil
	})
}

type auditFilter struct {
	query, method, result string
	from, to              int64
}

func parseAuditFilter(c *gin.Context) (auditFilter, error) {
	filter := auditFilter{
		query:  strings.ToLower(strings.TrimSpace(c.Query("q"))),
		method: strings.ToUpper(strings.TrimSpace(c.Query("method"))),
		result: strings.TrimSpace(c.Query("result")),
	}
	switch filter.method {
	case "", http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return filter, errors.New("invalid method")
	}
	if filter.result != "" && filter.result != "success" && filter.result != "failure" {
		return filter, errors.New("result must be success or failure")
	}
	var err error
	if filter.from, err = parseRequestLogTimeBound(c.Query("from"), "from"); err != nil {
		return filter, err
	}
	if filter.to, err = parseRequestLogTimeBound(c.Query("to"), "to"); err != nil {
		return filter, err
	}
	if filter.to > 0 && filter.from > filter.to {
		return filter, errors.New("from must be less than or equal to to")
	}
	return filter, nil
}

func (f auditFilter) matches(event auditEvent) bool {
	if f.method != "" && f.method != event.Method {
		return false
	}
	if event.Timestamp < f.from || (f.to > 0 && event.Timestamp > f.to) {
		return false
	}
	success := event.Status >= 200 && event.Status < 400
	if f.result != "" && (f.result == "success") != success {
		return false
	}
	return f.query == "" || strings.Contains(strings.ToLower(event.Action), f.query) ||
		strings.Contains(event.Button, f.query) ||
		strings.Contains(strings.ToLower(event.AuthFile), f.query) ||
		strings.Contains(strings.ToLower(event.AuthIndex), f.query) ||
		strings.Contains(strings.ToLower(event.Route), f.query) ||
		strings.Contains(strings.ToLower(event.ClientIP), f.query)
}

func (h *Handler) GetAuditLogs(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	pagination, err := parseRequestLogPagination(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	filter, err := parseAuditFilter(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	items := make([]auditEvent, 0, pagination.pageSize)
	total := 0
	err = h.auditTransaction(true, func(tx *bbolt.Tx) error {
		events := tx.Bucket([]byte("events"))
		if events == nil {
			return nil
		}
		cursor := events.Cursor()
		for key, value := cursor.Last(); key != nil; key, value = cursor.Prev() {
			var event auditEvent
			if errDecode := json.Unmarshal(value, &event); errDecode != nil {
				return errDecode
			}
			if !filter.matches(event) {
				continue
			}
			// Keep the last available page if the requested page exceeds the total.
			if total/pagination.pageSize < pagination.page {
				if len(items) == pagination.pageSize {
					items = items[:0]
				}
				items = append(items, event)
			}
			total++
		}
		return nil
	})
	if err != nil {
		log.WithError(err).Error("management: failed to read audit logs")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to read audit logs"})
		return
	}
	totalPages := (total + pagination.pageSize - 1) / pagination.pageSize
	c.JSON(http.StatusOK, gin.H{
		"items": items, "page": min(pagination.page, max(1, totalPages)),
		"pageSize": pagination.pageSize, "total": total, "totalPages": totalPages,
	})
}
