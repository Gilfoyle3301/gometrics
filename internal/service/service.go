// Package service содержит общий сценарий обновления метрик для HTTP и gRPC.
package service

import (
	"context"
	"errors"
	"fmt"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	"go.uber.org/zap"
)

// ErrInvalidMetric помечает ошибку валидации батча.
var ErrInvalidMetric = errors.New("invalid metric")

// AuditNotifier получает событие аудита с именами метрик и IP клиента.
type AuditNotifier interface {
	Notify(metricNames []string, ipAddress string)
}

// Metrics — сценарий пакетного обновления метрик, общий для обоих транспортов.
type Metrics struct {
	storage models.Storage
	logger  *zap.SugaredLogger
	audit   AuditNotifier
}

// NewMetrics создаёт сервис пакетного обновления над хранилищем.
// logger и audit могут быть nil.
func NewMetrics(storage models.Storage, logger *zap.SugaredLogger, audit AuditNotifier) *Metrics {
	return &Metrics{
		storage: storage,
		logger:  logger,
		audit:   audit,
	}
}

// UpdateBatch валидирует батч целиком до записи, сохраняет его одним вызовом
// хранилища и при успехе отправляет одно событие аудита со всеми именами.
// Ошибки валидации оборачиваются ErrInvalidMetric; ошибки хранилища
// логируются и возвращаются как есть.
func (s *Metrics) UpdateBatch(ctx context.Context, batch []models.Metrics, ipAddress string) error {
	if len(batch) == 0 {
		return nil
	}

	for i := range batch {
		if err := models.ValidateMetric(&batch[i]); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidMetric, err)
		}
	}

	if err := s.storage.UpdateBatch(ctx, batch); err != nil {
		if s.logger != nil {
			s.logger.Errorw("failed to update metrics batch", "error", err)
		}
		return err
	}

	if s.audit != nil {
		names := make([]string, 0, len(batch))
		for i := range batch {
			names = append(names, batch[i].ID)
		}
		s.audit.Notify(names, ipAddress)
	}

	return nil
}
