package management

import (
	"net/http"
	"strings"
	"time"

	"github.com/MoeForge/moego/regexp"
	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

const (
	auditReadOnlyCall   = "management.audit.readOnlyCall"
	auditUpstreamStatus = "management.audit.upstreamStatus"
	auditAuthFile       = "management.audit.authFile"
	auditAuthIndex      = "management.audit.authIndex"
	auditAuthCount      = "management.audit.authCount"
)

// Only accept display identifiers from the resolved credential, never selectors,
// labels, raw runtime IDs or arbitrary metadata supplied by the caller.
var (
	auditFilePattern   = regexp.MustCompile(`(?i)^[\p{L}\p{N}_@+.-][\p{L}\p{N}_@+.() -]*\.json$`)
	auditIndexPattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	auditSecretPattern = regexp.MustCompile(`(?i)sk-|sess-|ghp_|github_pat_|AIza|hf_|pk_|rk_|eyJ|bearer|token|secret|api[-_ ]?key|[a-z0-9]{40,}`)
)

func setAuditCredential(c *gin.Context, file, index string) {
	file = strings.TrimSpace(file)
	if len(file) <= 255 && auditFilePattern.MatchString(file) && !auditSecretPattern.MatchString(file) {
		c.Set(auditAuthFile, file)
	}
	if auditIndexPattern.MatchString(index) && !auditSecretPattern.MatchString(index) {
		c.Set(auditAuthIndex, index)
	}
}

func managementRoute(c *gin.Context) string {
	return strings.TrimPrefix(strings.TrimPrefix(c.FullPath(), "/v0/management"), "/v8/management")
}

func managementAction(c *gin.Context) string {
	route := managementRoute(c)
	method := c.Request.Method
	if method == http.MethodGet {
		switch {
		case strings.HasSuffix(route, "-auth-url"), route == "/oauth/auth-url":
			return "oauth"
		case route == "/auth-files/download", route == "/credentials/download", route == "/usage/export",
			strings.Contains(route, "/:name"), route == "/request-log-by-id/:id", route == "/observability/logs/requests/:id":
			return "download"
		default:
			return ""
		}
	}
	switch route {
	case "", "/quota/fetch", "/oauth/antigravity/prompt-preview", "/codex/turn-state/external-device-login/poll":
		return ""
	case "/plugins/:id/quota":
		if method == http.MethodPost {
			return ""
		}
		return "quota_reset"
	case "/reset-quota", "/quota/reset", "/routing/cooldown/reset", "/plugins/:id/quota/reset":
		return "quota_reset"
	case "/logs", "/observability/logs":
		return "clear_logs"
	case "/api-call", "/requests/api-call":
		if c.GetBool(auditReadOnlyCall) {
			return ""
		}
		return "api_call"
	}
	switch {
	case strings.HasPrefix(route, "/auth-files"), strings.HasPrefix(route, "/credentials"), route == "/vertex/import":
		return "credential"
	case strings.HasPrefix(route, "/plugin"):
		return "plugin"
	case strings.HasPrefix(route, "/oauth/"), route == "/oauth-session", strings.HasPrefix(route, "/codex/turn-state/external-"):
		return "oauth"
	case method == http.MethodPost:
		return "management"
	default:
		return "config"
	}
}

// Only accept panel labels for matching routes. A label cannot override the observed action or outcome.
func auditButton(c *gin.Context, action string) string {
	button := c.GetHeader("X-CPAMP-Audit-Button")
	if button == "" || action == "auth_denied" {
		return ""
	}
	route := managementRoute(c)
	method := c.Request.Method
	var match bool
	switch button {
	case "accounts.enable", "accounts.disable", "accounts.batch_enable", "accounts.batch_disable",
		"monitoring_center.enable", "monitoring_center.disable":
		match = route == "/auth-files/status" || route == "/credentials/status"
	case "accounts.priority", "accounts.restore_default_priority", "accounts.weight", "accounts.note",
		"accounts.batch_priority", "accounts.batch_weight", "accounts.websocket_on", "accounts.websocket_off",
		"accounts.save_config", "accounts.refresh_token":
		match = route == "/auth-files/fields" || route == "/credentials/fields" || route == "/auth-files/download" || route == "/auth-files" && method == http.MethodPost
	case "accounts.delete", "accounts.batch_delete", "monitoring_center.delete":
		match = (route == "/auth-files" || route == "/credentials") && method == http.MethodDelete
	case "accounts.upload":
		match = (route == "/auth-files" || route == "/credentials") && method == http.MethodPost
	case "accounts.download", "accounts.batch_download":
		match = route == "/auth-files/download" || route == "/credentials/download"
	case "accounts.rename":
		match = route == "/credentials/rename" || route == "/auth-files/download"
	case "accounts.reset_codex", "accounts.reset_claude":
		match = route == "/reset-quota" || route == "/api-call"
	case "accounts.clear_cooldown":
		match = route == "/reset-quota"
	case "accounts.save_alias", "accounts.delete_alias":
		match = route == "/oauth-model-alias"
	case "accounts.save_excluded", "accounts.delete_excluded":
		match = route == "/oauth-excluded-models"
	case "oauth.login":
		match = strings.HasSuffix(route, "-auth-url") || route == "/oauth/auth-url"
	case "oauth.cancel_login":
		match = route == "/oauth-session" || route == "/oauth/session"
	case "oauth.import":
		match = route == "/vertex/import"
	case "plugins.install":
		match = route == "/plugin-store/:id/install" || route == "/plugins/store/:id/install"
	case "plugins.delete":
		match = route == "/plugins/:id" && method == http.MethodDelete
	case "plugins.enable", "plugins.disable":
		match = route == "/plugins/:id/enabled"
	case "plugins.save_config":
		match = route == "/plugins/:id/config"
	case "plugins.reset_quota":
		match = action == "quota_reset" && strings.HasPrefix(route, "/plugins/")
	case "logs.clear":
		match = action == "clear_logs"
	case "logs.download_user":
		match = route == "/observability/logs/requests/file/:name"
	case "logs.download_request":
		match = route == "/request-log-by-id/:id" || route == "/observability/logs/requests/:id"
	case "logs.download_error":
		match = route == "/request-error-logs/:name" || route == "/observability/logs/errors/:name"
	case "logs.download_success":
		match = route == "/request-success-logs/:name"
	case "logs.download_formatted":
		match = route == "/request-error-logs/:name/formatted" || route == "/request-success-logs/:name/formatted"
	case "logs.save_policy":
		match = route == "/config/*path" && c.Param("path") == "/observability/logs"
	case "logs.request_log_on", "logs.request_log_off":
		match = route == "/request-log"
	case "logs.success_log_on", "logs.success_log_off":
		match = route == "/success-request-log"
	case "logs.file_log_on", "logs.file_log_off":
		match = route == "/logging-to-file"
	case "config_management.save_config":
		match = route == "/config.yaml"
	case "config_management.save_key", "config_management.delete_key":
		match = route == "/api-keys"
	case "ai_providers.test":
		match = action == "api_call"
	case "ai_providers.save", "ai_providers.delete", "ai_providers.enable", "ai_providers.disable",
		"ai_providers.priority", "ai_providers.health_apply", "ai_providers.websocket_on", "ai_providers.websocket_off",
		"ai_providers.cloak_on", "ai_providers.cloak_off", "ai_providers.cooling_policy":
		match = (strings.HasSuffix(route, "-api-key") || route == "/openai-compatibility") &&
			(method == http.MethodDelete) == (button == "ai_providers.delete")
	case "proxy_configs.save", "proxy_configs.delete":
		match = route == "/proxy-url"
	case "proxy_gateway.save_config":
		match = route == "/proxy-gateway"
	case "proxy_gateway.save_probe":
		match = route == "/codex/turn-state/probe-config"
	case "proxy_gateway.test_static", "proxy_gateway.test_source", "proxy_gateway.test_gateway":
		match = route == "/proxy-gateway/test"
	case "proxy_gateway.probe":
		match = route == "/codex/turn-state/probe"
	case "proxy_gateway.login":
		match = strings.HasPrefix(route, "/codex/turn-state/external-")
	case "usage_analytics.export":
		match = route == "/usage/export"
	}
	if match {
		return button
	}
	return ""
}

func (h *Handler) recordAudit(c *gin.Context, clientIP string, started time.Time, action string) {
	// Record the route template only: actual paths, queries and payloads may contain secrets.
	if action == "" || h.logDir == "" || c.FullPath() == "" {
		return
	}
	status := c.Writer.Status()
	if upstream := c.GetInt(auditUpstreamStatus); status == http.StatusOK && upstream != 0 {
		status = upstream
	}
	event := auditEvent{
		Timestamp: started.Unix(), Action: action, Button: auditButton(c, action), Method: c.Request.Method,
		Route: c.FullPath(), ClientIP: clientIP, Status: status, DurationMS: time.Since(started).Milliseconds(),
	}
	if action == "credential" {
		event.AuthFile = c.GetString(auditAuthFile)
		event.AuthIndex = c.GetString(auditAuthIndex)
		event.AuthCount = c.GetInt(auditAuthCount)
	}
	if err := h.appendAuditEvent(event); err != nil {
		log.WithError(err).Error("management: could not persist audit event")
	}
}
