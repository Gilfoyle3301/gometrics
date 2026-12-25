package grpcserver

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Gilfoyle3301/gometrics/internal/audit"
	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type captureObserver struct {
	events chan audit.Event
}

func (o *captureObserver) Update(e audit.Event) error {
	o.events <- e
	return nil
}

func (o *captureObserver) Close() error { return nil }

type failingStorage struct {
	models.Storage
}

func (failingStorage) UpdateBatch(ctx context.Context, batch []models.Metrics) error {
	return errors.New("storage failure")
}

func TestUpdateMetricsStoresBatch(t *testing.T) {
	storage := models.NewMemStorage()
	obs := &captureObserver{events: make(chan audit.Event, 1)}
	notifier := audit.NewNotifier(nil, obs)
	defer notifier.Close()

	s := New(storage, nil, notifier)

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-real-ip", "192.168.1.42"))
	_, err := s.UpdateMetrics(ctx, pb.UpdateMetricsRequest_builder{
		Metrics: []*pb.Metric{
			pb.Metric_builder{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 123.45}.Build(),
			pb.Metric_builder{Id: "PollCount", Type: pb.Metric_COUNTER, Delta: 5}.Build(),
		},
	}.Build())
	require.NoError(t, err)

	gauge, err := storage.Get(context.Background(), "Alloc", models.Gauge)
	require.NoError(t, err)
	require.NotNil(t, gauge.Value)
	assert.Equal(t, 123.45, *gauge.Value)

	counter, err := storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, counter.Delta)
	assert.EqualValues(t, 5, *counter.Delta)

	_, err = s.UpdateMetrics(ctx, pb.UpdateMetricsRequest_builder{
		Metrics: []*pb.Metric{
			pb.Metric_builder{Id: "PollCount", Type: pb.Metric_COUNTER, Delta: 3}.Build(),
		},
	}.Build())
	require.NoError(t, err)

	counter, err = storage.Get(context.Background(), "PollCount", models.Counter)
	require.NoError(t, err)
	require.NotNil(t, counter.Delta)
	assert.EqualValues(t, 8, *counter.Delta, "counter deltas must accumulate")

	select {
	case e := <-obs.events:
		assert.ElementsMatch(t, []string{"Alloc", "PollCount"}, e.Metrics)
		assert.Equal(t, "192.168.1.42", e.IPAddress)
	case <-time.After(time.Second):
		t.Fatal("audit event not received")
	}
}

func TestUpdateMetricsEmptyBatch(t *testing.T) {
	storage := models.NewMemStorage()
	s := New(storage, nil, nil)

	_, err := s.UpdateMetrics(context.Background(), pb.UpdateMetricsRequest_builder{}.Build())
	require.NoError(t, err)

	all, err := storage.GetAll(context.Background())
	require.NoError(t, err)
	assert.Empty(t, all)
}

func TestUpdateMetricsInvalidArgument(t *testing.T) {
	s := New(models.NewMemStorage(), nil, nil)

	_, err := s.UpdateMetrics(context.Background(), pb.UpdateMetricsRequest_builder{
		Metrics: []*pb.Metric{nil},
	}.Build())
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	_, err = s.UpdateMetrics(context.Background(), pb.UpdateMetricsRequest_builder{
		Metrics: []*pb.Metric{
			pb.Metric_builder{Id: "Bad", Type: pb.Metric_MType(42)}.Build(),
		},
	}.Build())
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestUpdateMetricsStorageError(t *testing.T) {
	s := New(failingStorage{}, nil, nil)

	_, err := s.UpdateMetrics(context.Background(), pb.UpdateMetricsRequest_builder{
		Metrics: []*pb.Metric{
			pb.Metric_builder{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 1}.Build(),
		},
	}.Build())
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Equal(t, "internal error", status.Convert(err).Message(),
		"storage error details must not leak to the client")
}
