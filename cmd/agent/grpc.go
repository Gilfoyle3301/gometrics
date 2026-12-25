package main

import (
	"context"
	"net/url"
	"strings"
	"time"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"google.golang.org/grpc/metadata"
)

const grpcReportTimeout = 5 * time.Second

func (a *Agent) sendBatchGRPC(ctx context.Context, metrics []models.Metrics) error {
	pms := make([]*pb.Metric, 0, len(metrics))
	for _, m := range metrics {
		var pm *pb.Metric
		switch m.MType {
		case models.Gauge:
			b := pb.Metric_builder{Id: m.ID, Type: pb.Metric_GAUGE}
			if m.Value != nil {
				b.Value = *m.Value
			}
			pm = b.Build()
		case models.Counter:
			b := pb.Metric_builder{Id: m.ID, Type: pb.Metric_COUNTER}
			if m.Delta != nil {
				b.Delta = *m.Delta
			}
			pm = b.Build()
		default:
			continue
		}
		pms = append(pms, pm)
	}

	callCtx, cancel := context.WithTimeout(ctx, grpcReportTimeout)
	defer cancel()
	if a.grpcRealIP != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx, "x-real-ip", a.grpcRealIP)
	}

	req := pb.UpdateMetricsRequest_builder{Metrics: pms}.Build()
	if _, err := pb.NewMetricsClient(a.grpcConn).UpdateMetrics(callCtx, req); err != nil {
		return err
	}

	a.resetCounters(metrics)
	return nil
}

func grpcTarget(addr string) string {
	if strings.Contains(addr, "://") {
		if u, err := url.Parse(addr); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return addr
}
