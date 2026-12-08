package main

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"time"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const grpcReportTimeout = 5 * time.Second

func (a *Agent) sendBatchGRPC(ctx context.Context, metrics []models.Metrics) bool {
	if a.grpcConn == nil {
		return false
	}

	req := &pb.UpdateMetricsRequest{Metrics: make([]*pb.Metric, 0, len(metrics))}
	for _, m := range metrics {
		pm := &pb.Metric{Id: m.ID}
		switch m.MType {
		case models.Gauge:
			pm.Type = pb.Metric_GAUGE
			if m.Value != nil {
				pm.Value = *m.Value
			}
		case models.Counter:
			pm.Type = pb.Metric_COUNTER
			if m.Delta != nil {
				pm.Delta = *m.Delta
			}
		default:
			continue
		}
		req.Metrics = append(req.Metrics, pm)
	}

	callCtx, cancel := context.WithTimeout(ctx, grpcReportTimeout)
	defer cancel()
	if a.realIP != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx, "x-real-ip", a.realIP)
	}

	_, err := pb.NewMetricsClient(a.grpcConn).UpdateMetrics(callCtx, req)
	if err == nil {
		for _, m := range metrics {
			if m.MType == models.Counter && m.Delta != nil {
				a.updateCounter(m.ID, -*m.Delta)
			}
		}
		return true
	}

	if status.Code(err) == codes.Unavailable {
		slog.Warn("grpc server unavailable, falling back to http", "error", err)
		return false
	}

	slog.Error("grpc update failed", "error", err)
	return true
}

func grpcTarget(addr string) string {
	if strings.Contains(addr, "://") {
		if u, err := url.Parse(addr); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return addr
}
