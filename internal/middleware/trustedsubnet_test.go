package middleware

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustedSubnetMiddlewareNilSubnetPassthrough(t *testing.T) {
	h := TrustedSubnetMiddleware(echoHandler(), nil)

	req := httptest.NewRequest(http.MethodPost, "/update", bytes.NewReader([]byte("body")))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "body", w.Body.String())
}

func TestTrustedSubnetMiddlewareIPv4(t *testing.T) {
	_, subnet, err := net.ParseCIDR("192.168.1.0/24")
	require.NoError(t, err)

	tests := []struct {
		name   string
		realIP string
		want   int
	}{
		{"inside subnet", "192.168.1.42", http.StatusOK},
		{"network address", "192.168.1.0", http.StatusOK},
		{"broadcast address", "192.168.1.255", http.StatusOK},
		{"outside subnet", "192.168.2.1", http.StatusForbidden},
		{"other network", "10.0.0.1", http.StatusForbidden},
		{"missing header", "", http.StatusForbidden},
		{"invalid ip", "not-an-ip", http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := TrustedSubnetMiddleware(echoHandler(), subnet)

			req := httptest.NewRequest(http.MethodPost, "/update", bytes.NewReader([]byte("body")))
			if tt.realIP != "" {
				req.Header.Set("X-Real-IP", tt.realIP)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			assert.Equal(t, tt.want, w.Code)
		})
	}
}

func TestTrustedSubnetMiddlewareIPv6(t *testing.T) {
	_, subnet, err := net.ParseCIDR("2001:db8::/32")
	require.NoError(t, err)

	h := TrustedSubnetMiddleware(echoHandler(), subnet)

	req := httptest.NewRequest(http.MethodPost, "/update", nil)
	req.Header.Set("X-Real-IP", "2001:db8::1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	req = httptest.NewRequest(http.MethodPost, "/update", nil)
	req.Header.Set("X-Real-IP", "2001:db9::1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestTrustedSubnetMiddlewareSkipsNonUpdatePaths(t *testing.T) {
	_, subnet, err := net.ParseCIDR("192.168.1.0/24")
	require.NoError(t, err)

	h := TrustedSubnetMiddleware(echoHandler(), subnet)

	for _, path := range []string{"/", "/value", "/value/gauge/Alloc", "/ping"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, path)
	}

	req := httptest.NewRequest(http.MethodPost, "/updates/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}
