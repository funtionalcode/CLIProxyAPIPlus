package middleware

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	signedNewAPIUserHeader  = "X-New-Api-Log-User"
	newAPIUserLogHeader     = "X-New-Api-User-Id"
	newAPIUserLogContextKey = "cpa.new_api_log_user_id"
)

// NewAPIUserLogContext consumes a gateway annotation for request logging only.
// Neither the claimed user nor its signature is forwarded to model providers.
func NewAPIUserLogContext(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		headers := c.Request.Header
		claim := headers.Get(signedNewAPIUserHeader)
		headers.Del(signedNewAPIUserHeader)
		headers.Del(newAPIUserLogHeader)
		if secret != "" && claim != "" {
			id, signature, ok := strings.Cut(claim, ".")
			userID, err := strconv.ParseUint(id, 10, 64)
			requestID := headers.Get("X-Oneapi-Request-Id")
			if ok && err == nil && userID > 0 && id == strconv.FormatUint(userID, 10) && requestID != "" && len(signature) == sha256.Size*2 {
				provided, errDecode := hex.DecodeString(signature)
				mac := hmac.New(sha256.New, []byte(secret))
				_, _ = io.WriteString(mac, id+"\n"+requestID)
				if errDecode == nil && hmac.Equal(provided, mac.Sum(nil)) {
					c.Set(newAPIUserLogContextKey, id)
				}
			}
		}
		c.Next()
	}
}
