package middleware

import (
	"net/netip"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/MoeForge/moego/base64"
	"github.com/gin-gonic/gin"
)

const (
	legacyNewAPIUserLogHeader     = "X-New-Api-Log-User"
	newAPIUserLogHeader           = "X-New-Api-User-Id"
	newAPIUserNameLogHeader       = "X-New-Api-User-Name"
	newAPIUserLogContextKey       = "cpa.new_api_log_user_id"
	newAPIUserNameLogContextKey   = "cpa.new_api_log_user_name"
	newAPIUserNameMaxBytes        = 80
	newAPIUserNameMaxEncodedBytes = 107
	newAPIUserNameMaxRunes        = 20
)

// NewAPIUserLogContext accepts a user ID only from the configured TCP peer.
func NewAPIUserLogContext(trustedPeerIP string) gin.HandlerFunc {
	trustedPeer, err := netip.ParseAddr(trustedPeerIP)
	if err != nil || trustedPeer.Zone() != "" {
		trustedPeer = netip.Addr{}
	} else {
		trustedPeer = trustedPeer.Unmap()
	}

	return func(c *gin.Context) {
		headers := c.Request.Header
		idValues := headers.Values(newAPIUserLogHeader)
		nameValues := headers.Values(newAPIUserNameLogHeader)
		headers.Del(legacyNewAPIUserLogHeader)
		headers.Del(newAPIUserLogHeader)
		headers.Del(newAPIUserNameLogHeader)

		remotePeer, err := netip.ParseAddrPort(c.Request.RemoteAddr)
		if trustedPeer.IsValid() && err == nil && remotePeer.Addr().Unmap() == trustedPeer && len(idValues) == 1 {
			id := idValues[0]
			userID, err := strconv.ParseUint(id, 10, 64)
			if err == nil && userID > 0 && id == strconv.FormatUint(userID, 10) {
				c.Set(newAPIUserLogContextKey, id)
				if len(nameValues) == 1 && len(nameValues[0]) <= newAPIUserNameMaxEncodedBytes {
					if decoded, errDecode := base64.RawURLEncoding.DecodeString(nameValues[0]); errDecode == nil && validNewAPIUserName(decoded) {
						c.Set(newAPIUserNameLogContextKey, string(decoded))
					}
				}
			}
		}
		c.Next()
	}
}

func validNewAPIUserName(value []byte) bool {
	if len(value) == 0 || len(value) > newAPIUserNameMaxBytes || !utf8.Valid(value) {
		return false
	}
	count := 0
	for _, r := range string(value) {
		count++
		if count > newAPIUserNameMaxRunes || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
