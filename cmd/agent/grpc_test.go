package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type mockMetricsServer struct {
	pb.UnimplementedMetricsServer
	mu       sync.Mutex
	requests []*pb.UpdateMetricsRequest
	metadata []metadata.MD
	err      error
}

func (s *mockMetricsServer) UpdateMetrics(ctx context.Context, req *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	md, _ := metadata.FromIncomingContext(ctx)
	s.requests = append(s.requests, req)
	s.metadata = append(s.metadata, md)
	return pb.UpdateMetricsResponse_builder{}.Build(), nil
}

func startMockGRPC(t *testing.T, srv pb.MetricsServer) (*grpc.ClientConn, string) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := grpc.NewServer()
	pb.RegisterMetricsServer(s, srv)
	go s.Serve(ln)
	t.Cleanup(s.Stop)

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	return conn, ln.Addr().String()
}

type stubUDPConn struct {
	net.Conn
	local net.Addr
}

func (c stubUDPConn) LocalAddr() net.Addr { return c.local }
func (c stubUDPConn) Close() error        { return nil }

func TestReportMetricsGRPCBatch(t *testing.T) {
	mock := &mockMetricsServer{}
	conn, addr := startMockGRPC(t, mock)

	a := NewAgent("http://"+addr, "", 1).WithGRPCConn(conn)
	a.updateGauge("Alloc", 123.45)
	a.updateCounter("PollCount", 3)

	a.reportMetrics(context.Background(), &http.Client{Timeout: time.Second})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	require.Len(t, mock.requests, 1, "all metrics must be sent in a single batch")
	require.Len(t, mock.requests[0].GetMetrics(), 2)

	byID := make(map[string]*pb.Metric, 2)
	for _, m := range mock.requests[0].GetMetrics() {
		byID[m.GetId()] = m
	}
	assert.Equal(t, pb.Metric_GAUGE, byID["Alloc"].GetType())
	assert.Equal(t, 123.45, byID["Alloc"].GetValue())
	assert.Equal(t, pb.Metric_COUNTER, byID["PollCount"].GetType())
	assert.EqualValues(t, 3, byID["PollCount"].GetDelta())

	require.Len(t, mock.metadata, 1)
	assert.Equal(t, []string{"127.0.0.1"}, mock.metadata[0].Get("x-real-ip"))

	pollCount, err := a.storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, pollCount.Delta)
	assert.EqualValues(t, 0, *pollCount.Delta, "counters must be reset after successful grpc send")
}

func TestSendBatchGRPCContract(t *testing.T) {
	t.Run("success returns nil", func(t *testing.T) {
		mock := &mockMetricsServer{}
		conn, addr := startMockGRPC(t, mock)

		a := NewAgent("http://"+addr, "", 1).WithGRPCConn(conn)
		a.updateGauge("Alloc", 1)

		metrics, err := a.storage.GetAll(context.Background())
		require.NoError(t, err)

		assert.NoError(t, a.sendBatchGRPC(context.Background(), metrics))
	})

	t.Run("failure returns the grpc error", func(t *testing.T) {
		mock := &mockMetricsServer{err: status.Error(codes.PermissionDenied, "untrusted")}
		conn, addr := startMockGRPC(t, mock)

		a := NewAgent("http://"+addr, "", 1).WithGRPCConn(conn)
		a.updateCounter("PollCount", 7)

		metrics, err := a.storage.GetAll(context.Background())
		require.NoError(t, err)

		err = a.sendBatchGRPC(context.Background(), metrics)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))

		pollCount, err := a.storage.Get(context.Background(), "PollCount", models.Counter)
		require.NoError(t, err)
		require.NotNil(t, pollCount.Delta)
		assert.EqualValues(t, 7, *pollCount.Delta, "counters must not be reset on error")
	})
}

func TestReportMetricsGRPCPermissionDeniedKeepsCounters(t *testing.T) {
	mock := &mockMetricsServer{err: status.Error(codes.PermissionDenied, "untrusted")}
	conn, addr := startMockGRPC(t, mock)

	a := NewAgent("http://"+addr, "", 1).WithGRPCConn(conn)
	a.updateCounter("PollCount", 7)

	a.reportMetrics(context.Background(), &http.Client{Timeout: time.Second})

	pollCount, err := a.storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, pollCount.Delta)
	assert.EqualValues(t, 7, *pollCount.Delta,
		"permission denied must not reset counters nor fall back to http")
}

func TestReportMetricsGRPCUnavailableFallsBackToHTTP(t *testing.T) {
	var requestCount atomic.Int32

	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/updates/", r.URL.Path, "fallback must use the batch endpoint")
		requestCount.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer httpServer.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	deadAddr := ln.Addr().String()
	require.NoError(t, ln.Close())

	conn, err := grpc.NewClient(deadAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()

	a := NewAgent(httpServer.URL, "", 1).WithGRPCConn(conn)
	a.updateGauge("Alloc", 1)
	a.updateCounter("PollCount", 2)

	a.reportMetrics(context.Background(), &http.Client{Timeout: time.Second})

	assert.EqualValues(t, 1, requestCount.Load(), "http fallback must deliver all metrics in one batch request")

	pollCount, err := a.storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, pollCount.Delta)
	assert.EqualValues(t, 0, *pollCount.Delta, "counters must be reset after successful http fallback")
}

func TestWithGRPCConnUsesTargetForLocalIP(t *testing.T) {
	orig := dialUDP
	defer func() { dialUDP = orig }()

	var dialed []string
	dialUDP = func(addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return stubUDPConn{local: &net.UDPAddr{IP: net.ParseIP("10.0.0.7"), Port: 1234}}, nil
	}

	mock := &mockMetricsServer{}
	conn, addr := startMockGRPC(t, mock)

	a := NewAgent("http://192.0.2.1:8080", "", 1).WithGRPCConn(conn)
	assert.Equal(t, "10.0.0.7", a.grpcRealIP)
	require.NotEmpty(t, dialed)
	assert.Equal(t, addr, dialed[len(dialed)-1], "local IP must be resolved against the grpc target, not the http address")

	a.updateGauge("Alloc", 1)
	a.reportMetrics(context.Background(), &http.Client{Timeout: time.Second})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	require.Len(t, mock.metadata, 1)
	assert.Equal(t, []string{"10.0.0.7"}, mock.metadata[0].Get("x-real-ip"))
}

func writeSelfSignedCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	require.NoError(t, err)

	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	return certFile, keyFile
}

func TestReportMetricsGRPCTLS(t *testing.T) {
	certFile, keyFile := writeSelfSignedCert(t)

	serverCreds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
	require.NoError(t, err)

	mock := &mockMetricsServer{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := grpc.NewServer(grpc.Creds(serverCreds))
	pb.RegisterMetricsServer(s, mock)
	go s.Serve(ln)
	t.Cleanup(s.Stop)

	clientCreds, err := credentials.NewClientTLSFromFile(certFile, "")
	require.NoError(t, err)
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(clientCreds))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	a := NewAgent("http://"+ln.Addr().String(), "", 1).WithGRPCConn(conn)
	a.updateGauge("Alloc", 42)

	a.reportMetrics(context.Background(), &http.Client{Timeout: 5 * time.Second})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	require.Len(t, mock.requests, 1, "batch must be delivered over TLS")
	require.Len(t, mock.requests[0].GetMetrics(), 1)
	assert.Equal(t, "Alloc", mock.requests[0].GetMetrics()[0].GetId())
	assert.Equal(t, 42.0, mock.requests[0].GetMetrics()[0].GetValue())
}

func TestGRPCTarget(t *testing.T) {
	assert.Equal(t, "localhost:8080", grpcTarget("http://localhost:8080"))
	assert.Equal(t, "localhost:8081", grpcTarget("localhost:8081"))
	assert.Equal(t, "127.0.0.1:9090", grpcTarget("https://127.0.0.1:9090"))
}
