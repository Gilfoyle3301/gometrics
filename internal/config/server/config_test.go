package server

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
	assert.Nil(t, cfg.StoreInterval)
	assert.Nil(t, cfg.FileStoragePath)
	assert.Nil(t, cfg.Restore)
	assert.Nil(t, cfg.DatabaseDSN)
	assert.Nil(t, cfg.Key)
	assert.Nil(t, cfg.TrustedSubnet)
	assert.Nil(t, cfg.GRPCAddress)
}

func TestConfigTrustedSubnetEnv(t *testing.T) {
	t.Setenv("TRUSTED_SUBNET", "192.168.1.0/24")

	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	require.NotNil(t, cfg.TrustedSubnet)
	assert.Equal(t, "192.168.1.0/24", *cfg.TrustedSubnet)
}

func TestConfigTrustedSubnetEnvUnset(t *testing.T) {
	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	assert.Nil(t, cfg.TrustedSubnet)
}

func TestConfigGRPCAddressEnv(t *testing.T) {
	t.Setenv("GRPC_ADDRESS", "localhost:9090")

	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	require.NotNil(t, cfg.GRPCAddress)
	assert.Equal(t, "localhost:9090", *cfg.GRPCAddress)
}

func TestConfigGRPCTLSEnv(t *testing.T) {
	t.Setenv("GRPC_TLS_CERT", "/tmp/cert.pem")
	t.Setenv("GRPC_TLS_KEY", "/tmp/key.pem")

	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	require.NotNil(t, cfg.GRPCTLSCert)
	assert.Equal(t, "/tmp/cert.pem", *cfg.GRPCTLSCert)
	require.NotNil(t, cfg.GRPCTLSKey)
	assert.Equal(t, "/tmp/key.pem", *cfg.GRPCTLSKey)
}

func TestConfigGRPCTLSEnvUnset(t *testing.T) {
	cfg := NewConfig()
	require.NoError(t, env.Parse(cfg))
	assert.Nil(t, cfg.GRPCTLSCert)
	assert.Nil(t, cfg.GRPCTLSKey)
}
