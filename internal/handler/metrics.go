// Package handler содержит HTTP-хендлеры сервера метрик: приём обновлений,
// выдачу значений, главную страницу со сводкой и проверку доступности БД.
package handler

import (
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"

	models "github.com/Gilfoyle3301/gometrics/internal/model"
	"github.com/Gilfoyle3301/gometrics/internal/service"
	"github.com/Gilfoyle3301/gometrics/internal/templates"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

var pageTemplate = template.Must(
	template.ParseFS(templates.TemplFS, "dashboard.html"),
)

const expectedParts = 3

// PageData — данные для шаблона главной HTML-страницы сервера.
type PageData struct {
	Metrics      []models.MetricRow
	Total        int
	GaugeCount   int
	CounterCount int
}

type AuditNotifier interface {
	Notify(metricNames []string, ipAddress string)
}

// Handler — HTTP-хендлеры метрик: приём обновлений, выдача значений
// и главная страница со сводкой.
type Handler struct {
	storage models.Storage
	logger  *zap.SugaredLogger
	audit   AuditNotifier
	batch   *service.Metrics
}

// Option настраивает Handler при создании.
type Option func(*Handler)

// WithAudit возвращает опцию, подключающую нотификатор аудита.
// nil отключает аудит.
func WithAudit(n AuditNotifier) Option {
	return func(h *Handler) {
		if n != nil {
			h.audit = n
		}
	}
}

// New создаёт хендлер метрик над указанным хранилищем. logger может быть nil.
func New(s models.Storage, logger *zap.SugaredLogger, opts ...Option) *Handler {
	h := &Handler{
		storage: s,
		logger:  logger,
	}
	for _, opt := range opts {
		opt(h)
	}
	var batchAudit service.AuditNotifier
	if h.audit != nil {
		batchAudit = h.audit
	}
	h.batch = service.NewMetrics(s, logger, batchAudit)
	return h
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// UpdateMetrics обрабатывает POST /update/{type}/{name}/{value}: сохраняет
// метрику из параметров URL и при успехе отправляет событие аудита.
func (h *Handler) UpdateMetrics(w http.ResponseWriter, r *http.Request) {
	parts := mux.Vars(r)
	if len(parts) != expectedParts {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	metricType := parts["type"]
	metricName := parts["name"]
	metricValueStr := parts["value"]

	metric := &models.Metrics{
		ID:    metricName,
		MType: metricType,
	}

	switch metricType {
	case models.Gauge:
		value, err := strconv.ParseFloat(metricValueStr, 64)
		if err != nil {
			http.Error(w, "Invalid gauge value", http.StatusBadRequest)
			return
		}
		metric.Value = &value

	case models.Counter:
		delta, err := strconv.ParseInt(metricValueStr, 10, 64)
		if err != nil {
			http.Error(w, "Invalid counter value", http.StatusBadRequest)
			return
		}
		metric.Delta = &delta

	default:
		http.Error(w, "Unknown metric type", http.StatusBadRequest)
		return
	}

	if err := h.storage.Update(r.Context(), metric); err != nil {
		if h.logger != nil {
			h.logger.Errorw("failed to update metric", "error", err)
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		h.audit.Notify([]string{metricName}, clientIP(r))
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

// UpdateMetric обрабатывает POST /update: сохраняет метрику из JSON-тела
// и при успехе отправляет событие аудита.
func (h *Handler) UpdateMetric(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "Invalid Content-Type", http.StatusBadRequest)
		return
	}

	var metric models.Metrics
	if err := json.NewDecoder(r.Body).Decode(&metric); err != nil {
		http.Error(w, "Invalid metric data", http.StatusBadRequest)
		return
	}

	if err := models.ValidateMetric(&metric); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.storage.Update(r.Context(), &metric); err != nil {
		if h.logger != nil {
			h.logger.Errorw("failed to update metric", "error", err)
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		h.audit.Notify([]string{metric.ID}, clientIP(r))
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

// UpdateMetricsBatch обрабатывает POST /updates: сохраняет массив метрик
// из JSON-тела и при успехе отправляет одно событие аудита со всеми именами.
func (h *Handler) UpdateMetricsBatch(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "Invalid Content-Type", http.StatusBadRequest)
		return
	}

	var batch []models.Metrics
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		http.Error(w, "Invalid metric data", http.StatusBadRequest)
		return
	}

	if err := h.batch.UpdateBatch(r.Context(), batch, clientIP(r)); err != nil {
		if errors.Is(err, service.ErrInvalidMetric) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

// GetMetrics обрабатывает GET /value/{type}/{name} и возвращает значение
// метрики текстом.
func (h *Handler) GetMetrics(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	metricType := vars["type"]
	metricName := vars["name"]

	if metricType != models.Gauge && metricType != models.Counter {
		http.Error(w, "Invalid metric type", http.StatusBadRequest)
		return
	}

	metric, err := h.storage.Get(r.Context(), metricName, metricType)
	if err != nil {
		http.Error(w, "Metric not found", http.StatusNotFound)
		return
	}

	var valueStr string
	switch metric.MType {
	case models.Gauge:
		if metric.Value != nil {
			valueStr = strconv.FormatFloat(*metric.Value, 'f', -1, 64)
		}
	case models.Counter:
		if metric.Delta != nil {
			valueStr = strconv.FormatInt(*metric.Delta, 10)
		}
	default:
		http.Error(w, "Invalid metric type", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(valueStr))
}

// GetMetric обрабатывает POST /value: возвращает метрику в формате JSON
// по имени и типу из тела запроса.
func (h *Handler) GetMetric(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusBadRequest)
		return
	}

	var req models.Metrics
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid metric data", http.StatusBadRequest)
		return
	}

	metric, err := h.storage.Get(r.Context(), req.ID, req.MType)
	if err != nil {
		http.Error(w, "Metric not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(metric); err != nil {
		if h.logger != nil {
			h.logger.Errorw("failed to encode response", "error", err)
		}
	}
}

// MainPage обрабатывает GET / и рендерит HTML-таблицу всех сохранённых метрик.
func (h *Handler) MainPage(w http.ResponseWriter, r *http.Request) {
	slog.Info("Get main page")

	allMetrics, err := h.storage.GetAll(r.Context())
	if err != nil {
		http.Error(w, "Failed to load metrics", http.StatusInternalServerError)
		return
	}

	data := PageData{
		Metrics: make([]models.MetricRow, 0, len(allMetrics)),
	}

	for _, mt := range allMetrics {

		row := models.MetricRow{
			Name: mt.ID,
			Type: mt.MType,
		}

		switch mt.MType {
		case models.Gauge:
			if mt.Value != nil {
				row.Value = mt.Value
			}
			data.GaugeCount++
		case models.Counter:
			if mt.Delta != nil {
				row.Delta = mt.Delta
			}
			data.CounterCount++
		}

		data.Metrics = append(data.Metrics, row)
	}

	sort.Slice(data.Metrics, func(i, j int) bool {
		return data.Metrics[i].Name < data.Metrics[j].Name
	})

	data.Total = len(data.Metrics)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pageTemplate.Execute(w, data); err != nil {
		http.Error(w, "Failed to render page", http.StatusInternalServerError)
	}
}
