package middleware

import (
	"net/netip"
	"strconv"

	"github.com/gin-gonic/gin"
)

const (
	legacyNewAPIUserLogHeader = "X-New-Api-Log-User"
	newAPIUserLogHeader       = "X-New-Api-User-Id"
	newAPIUserLogContextKey   = "cpa.new_api_log_user_id"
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
		values := headers.Values(newAPIUserLogHeader)
		headers.Del(legacyNewAPIUserLogHeader)
		headers.Del(newAPIUserLogHeader)

		remotePeer, err := netip.ParseAddrPort(c.Request.RemoteAddr)
		if trustedPeer.IsValid() && err == nil && remotePeer.Addr().Unmap() == trustedPeer && len(values) == 1 {
			id := values[0]
			userID, err := strconv.ParseUint(id, 10, 64)
			if err == nil && userID > 0 && id == strconv.FormatUint(userID, 10) {
				c.Set(newAPIUserLogContextKey, id)
			}
		}
		c.Next()
	}
}
