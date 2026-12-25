// Package grpcserver реализует gRPC-сервер приёма метрик.
package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"net"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"github.com/Gilfoyle3301/gometrics/internal/service"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const realIPKey = "x-real-ip"

type AuditNotifier interface {
	Notify(metricNames []string, ipAddress string)
}

type Server struct {
	pb.UnimplementedMetricsServer
	batch *service.Metrics
}

func New(storage models.Storage, logger *zap.SugaredLogger, notifier AuditNotifier) *Server {
	var audit service.AuditNotifier
	if notifier != nil {
		audit = notifier
	}
	return &Server{
		batch: service.NewMetrics(storage, logger, audit),
	}
}

func (s *Server) UpdateMetrics(ctx context.Context, req *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	batch := make([]models.Metrics, 0, len(req.GetMetrics()))
	for _, m := range req.GetMetrics() {
		metric, err := fromProto(m)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		batch = append(batch, *metric)
	}

	if err := s.batch.UpdateBatch(ctx, batch, clientIP(ctx)); err != nil {
		if errors.Is(err, service.ErrInvalidMetric) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		return nil, status.Error(codes.Internal, "internal error")
	}

	return pb.UpdateMetricsResponse_builder{}.Build(), nil
}

func fromProto(m *pb.Metric) (*models.Metrics, error) {
	if m == nil {
		return nil, fmt.Errorf("metric is nil")
	}

	metric := &models.Metrics{ID: m.GetId()}
	switch m.GetType() {
	case pb.Metric_GAUGE:
		metric.MType = models.Gauge
		value := m.GetValue()
		metric.Value = &value
	case pb.Metric_COUNTER:
		metric.MType = models.Counter
		delta := m.GetDelta()
		metric.Delta = &delta
	default:
		return nil, fmt.Errorf("unsupported metric type: %s", m.GetType())
	}

	return metric, nil
}

func clientIP(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(realIPKey); len(vals) > 0 {
			return vals[0]
		}
	}
	if p, ok := peer.FromContext(ctx); ok {
		host, _, err := net.SplitHostPort(p.Addr.String())
		if err == nil {
			return host
		}
		return p.Addr.String()
	}
	return ""
}
