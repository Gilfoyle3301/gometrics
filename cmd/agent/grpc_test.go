package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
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
	return &pb.UpdateMetricsResponse{}, nil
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
	require.Len(t, mock.requests[0].Metrics, 2)

	byID := make(map[string]*pb.Metric, 2)
	for _, m := range mock.requests[0].Metrics {
		byID[m.Id] = m
	}
	assert.Equal(t, pb.Metric_GAUGE, byID["Alloc"].Type)
	assert.Equal(t, 123.45, byID["Alloc"].Value)
	assert.Equal(t, pb.Metric_COUNTER, byID["PollCount"].Type)
	assert.EqualValues(t, 3, byID["PollCount"].Delta)

	require.Len(t, mock.metadata, 1)
	assert.Equal(t, []string{"127.0.0.1"}, mock.metadata[0].Get("x-real-ip"))

	pollCount, err := a.storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, pollCount.Delta)
	assert.EqualValues(t, 0, *pollCount.Delta, "counters must be reset after successful grpc send")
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

	a.reportMetrics(context.Background(), &http.Client{Timeout: time.Second})

	assert.EqualValues(t, 1, requestCount.Load(), "http fallback must deliver the metric")
}

func TestGRPCTarget(t *testing.T) {
	assert.Equal(t, "localhost:8080", grpcTarget("http://localhost:8080"))
	assert.Equal(t, "localhost:8081", grpcTarget("localhost:8081"))
	assert.Equal(t, "127.0.0.1:9090", grpcTarget("https://127.0.0.1:9090"))
}
