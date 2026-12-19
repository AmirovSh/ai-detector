package main

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
)

const proxyUserHeader = "X-Auth-Request-User"

type proxyUserContextKey struct{}

func requireProxyUser(next http.Handler, trustedIPs map[netip.Addr]struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if _, trusted := trustedIPs[peer.Addr().Unmap()]; err != nil || !trusted {
			writeError(w, http.StatusForbidden, "untrusted_proxy", "Use the detector's authenticated web server.")
			return
		}

		values := r.Header.Values(proxyUserHeader)
		if len(values) != 1 {
			writeError(w, http.StatusUnauthorized, "proxy_user_required", "The web server must supply one verified user.")
			return
		}
		user := strings.TrimSpace(values[0])
		if user == "" || strings.IndexFunc(user, func(ch rune) bool {
			return ch <= ' ' || ch == ',' || ch == 127
		}) >= 0 {
			writeError(w, http.StatusUnauthorized, "proxy_user_required", "The web server must supply one verified user.")
			return
		}
		ctx := context.WithValue(r.Context(), proxyUserContextKey{}, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
