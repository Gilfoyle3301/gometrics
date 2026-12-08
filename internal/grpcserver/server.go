package grpcserver

import (
	"context"
	"fmt"
	"net"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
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
	storage models.Storage
	logger  *zap.SugaredLogger
	audit   AuditNotifier
}

func New(storage models.Storage, logger *zap.SugaredLogger, notifier AuditNotifier) *Server {
	s := &Server{
		storage: storage,
		logger:  logger,
	}
	if notifier != nil {
		s.audit = notifier
	}
	return s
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

	if len(batch) == 0 {
		return &pb.UpdateMetricsResponse{}, nil
	}

	if err := s.storage.UpdateBatch(ctx, batch); err != nil {
		if s.logger != nil {
			s.logger.Errorw("failed to update metrics batch", "error", err)
		}
		return nil, status.Error(codes.Internal, err.Error())
	}

	names := make([]string, 0, len(batch))
	for i := range batch {
		names = append(names, batch[i].ID)
	}
	if s.audit != nil {
		s.audit.Notify(names, clientIP(ctx))
	}

	return &pb.UpdateMetricsResponse{}, nil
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

	if err := models.ValidateMetric(metric); err != nil {
		return nil, err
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
