package management

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

func (h *Handler) ListNewAPIUserRequestLogs(c *gin.Context) {
	userID := queryNewAPIUserID(c)
	if userID == "" {
		return
	}
	pagination, err := parseRequestLogPagination(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	pagination.enabled = true
	filter, err := parseRequestLogFilter(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	dir := h.logDirectory()
	files, err := collectRequestLogFiles(dir, "")
	if err != nil && !os.IsNotExist(err) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list request logs"})
		return
	}
	names := make(map[string]struct{}, len(files))
	for _, file := range files {
		names[file.Name] = struct{}{}
	}
	matches := make([]requestLogFile, 0)
	for _, file := range filterRequestLogFiles(files, "", filter) {
		if original, isSuccessCopy := strings.CutPrefix(file.Name, "success-"); isSuccessCopy {
			if _, exists := names[original]; exists {
				continue
			}
		}
		if requestLogMatchesNewAPIUser(filepath.Join(dir, file.Name), userID) {
			matches = append(matches, file)
		}
	}
	c.Header("Cache-Control", "no-store")
	writeRequestLogFilesResponse(c, matches, pagination)
}

func (h *Handler) DownloadNewAPIUserRequestLog(c *gin.Context) {
	userID := queryNewAPIUserID(c)
	if userID == "" {
		return
	}
	path, info, ok := h.resolveRequestLogPath(c, "")
	if !ok {
		return
	}
	if !requestLogMatchesNewAPIUser(path, userID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "request log not found for this user"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.FileAttachment(path, info.Name())
}

func queryNewAPIUserID(c *gin.Context) string {
	value := c.Query("new_api_user_id")
	id, err := strconv.ParseUint(value, 10, 64)
	if err != nil || id == 0 || value != strconv.FormatUint(id, 10) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "new_api_user_id must be a positive integer"})
		return ""
	}
	return value
}

func requestLogMatchesNewAPIUser(path, userID string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	// Read only metadata; conversation bodies and upstream headers cannot match.
	scanner := bufio.NewScanner(io.LimitReader(file, 1<<20))
	if !scanner.Scan() || scanner.Text() != "=== REQUEST INFO ===" {
		return false
	}
	for scanner.Scan() && scanner.Text() != "=== HEADERS ===" {
		if strings.HasPrefix(scanner.Text(), "=== ") {
			return false
		}
	}
	for scanner.Scan() && scanner.Text() != "" {
		name, value, ok := strings.Cut(scanner.Text(), ": ")
		if !ok {
			return false
		}
		if name == logging.NewAPIUserLogField {
			return value == userID
		}
	}
	return false
}
