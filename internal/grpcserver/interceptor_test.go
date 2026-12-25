package grpcserver

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestTrustedSubnetUnaryInterceptor(t *testing.T) {
	_, subnet, err := net.ParseCIDR("192.168.1.0/24")
	require.NoError(t, err)

	tests := []struct {
		name    string
		subnet  *net.IPNet
		realIP  string
		wantErr codes.Code
	}{
		{"nil subnet passes", nil, "", codes.OK},
		{"inside subnet", subnet, "192.168.1.42", codes.OK},
		{"outside subnet", subnet, "10.0.0.1", codes.PermissionDenied},
		{"missing metadata", subnet, "", codes.PermissionDenied},
		{"invalid ip", subnet, "not-an-ip", codes.PermissionDenied},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interceptor := TrustedSubnetUnaryInterceptor(tt.subnet)

			ctx := context.Background()
			if tt.realIP != "" {
				ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("x-real-ip", tt.realIP))
			}

			called := false
			handler := func(ctx context.Context, req any) (any, error) {
				called = true
				return "ok", nil
			}

			resp, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, handler)
			assert.Equal(t, tt.wantErr, status.Code(err))
			if tt.wantErr == codes.OK {
				assert.True(t, called)
				assert.Equal(t, "ok", resp)
			} else {
				assert.False(t, called)
			}
		})
	}
}
