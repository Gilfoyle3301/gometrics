package middleware

import (
	"net"
	"net/http"
	"strings"

	"github.com/Gilfoyle3301/gometrics/internal/shared"
)

func TrustedSubnetMiddleware(h http.Handler, subnet *net.IPNet) http.Handler {
	if subnet == nil {
		return h
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/update") {
			h.ServeHTTP(w, r)
			return
		}

		ip := net.ParseIP(r.Header.Get(shared.RealIPHeader))
		if ip == nil || !subnet.Contains(ip) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		h.ServeHTTP(w, r)
	})
}
