package service

import (
	"context"
	"errors"
	"testing"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingStorage struct {
	models.Storage
	batches [][]models.Metrics
	err     error
}

func (s *recordingStorage) UpdateBatch(ctx context.Context, batch []models.Metrics) error {
	if s.err != nil {
		return s.err
	}
	s.batches = append(s.batches, batch)
	return nil
}

type recordingAudit struct {
	names []string
	ip    string
	calls int
}

func (a *recordingAudit) Notify(metricNames []string, ipAddress string) {
	a.names = metricNames
	a.ip = ipAddress
	a.calls++
}

func TestUpdateBatchEmptyIsNoOp(t *testing.T) {
	strg := &recordingStorage{}
	audit := &recordingAudit{}
	s := NewMetrics(strg, nil, audit)

	require.NoError(t, s.UpdateBatch(context.Background(), nil, "1.2.3.4"))
	assert.Empty(t, strg.batches)
	assert.Zero(t, audit.calls)
}

func TestUpdateBatchValidatesBeforeWrite(t *testing.T) {
	strg := &recordingStorage{}
	audit := &recordingAudit{}
	s := NewMetrics(strg, nil, audit)

	value := 1.0
	batch := []models.Metrics{
		{ID: "Valid", MType: models.Gauge, Value: &value},
		{ID: "Broken", MType: models.Gauge},
	}

	err := s.UpdateBatch(context.Background(), batch, "1.2.3.4")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInvalidMetric))
	assert.Empty(t, strg.batches, "invalid batch must not reach the storage")
	assert.Zero(t, audit.calls)
}

func TestUpdateBatchStorageError(t *testing.T) {
	storageErr := errors.New("storage failure")
	strg := &recordingStorage{err: storageErr}
	audit := &recordingAudit{}
	s := NewMetrics(strg, nil, audit)

	value := 1.0
	err := s.UpdateBatch(context.Background(), []models.Metrics{
		{ID: "Alloc", MType: models.Gauge, Value: &value},
	}, "1.2.3.4")
	assert.Equal(t, storageErr, err)
	assert.Zero(t, audit.calls, "audit must not fire on storage error")
}

func TestUpdateBatchSuccessNotifiesAudit(t *testing.T) {
	strg := &recordingStorage{}
	audit := &recordingAudit{}
	s := NewMetrics(strg, nil, audit)

	value := 1.5
	var delta int64 = 3
	batch := []models.Metrics{
		{ID: "Alloc", MType: models.Gauge, Value: &value},
		{ID: "PollCount", MType: models.Counter, Delta: &delta},
	}

	require.NoError(t, s.UpdateBatch(context.Background(), batch, "192.168.1.42"))
	require.Len(t, strg.batches, 1, "batch must be stored with a single call")
	assert.Equal(t, batch, strg.batches[0])
	assert.Equal(t, 1, audit.calls)
	assert.Equal(t, []string{"Alloc", "PollCount"}, audit.names)
	assert.Equal(t, "192.168.1.42", audit.ip)
}
