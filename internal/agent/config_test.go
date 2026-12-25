package agent

import (
	"testing"

	"github.com/caarlos0/env/v11"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewConfig(t *testing.T) {
	cfg := NewConfig()

	require.NotNil(t, cfg)
	assert.Nil(t, cfg.Address)
	assert.Nil(t, cfg.ReportInterval)
	assert.Nil(t, cfg.PollInterval)
	assert.Nil(t, cfg.Key)
	assert.Nil(t, cfg.RateLimit)
	assert.Nil(t, cfg.GRPCAddress)
}

func TestConfigGRPCTLSCAEnv(t *testing.T) {
	t.Setenv("GRPC_TLS_CA", "/tmp/ca.pem")

	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	require.NotNil(t, cfg.GRPCTLSCA)
	assert.Equal(t, "/tmp/ca.pem", *cfg.GRPCTLSCA)
}

func TestConfigGRPCTLSCAEnvUnset(t *testing.T) {
	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	assert.Nil(t, cfg.GRPCTLSCA)
}

func TestNormalizeAddress(t *testing.T) {
	tests := []struct {
		addr string
		want string
	}{
		{"localhost:8080", "http://localhost:8080"},
		{"http://localhost:8080", "http://localhost:8080"},
		{"https://metrics.example.com", "https://metrics.example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeAddress(tt.addr))
		})
	}
}
