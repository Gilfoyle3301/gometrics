// Package audit реализует аудит запросов по паттерну «Наблюдатель»:
// после успешного сохранения метрик событие аудита рассылается
// во все подключённые приёмники (файл, удалённый URL).
package audit

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

// eventQueueSize — ёмкость очереди событий аудита: Notify кладёт событие
// в буфер, поэтому при переполнении событие отбрасывается, а не блокирует
// запросную горутину.
const eventQueueSize = 1024

// drainTimeout — предельное время дренажа очереди при Close:
// даже если наблюдатели зависли, шатдаун сервера не растянется на часы.
const drainTimeout = 5 * time.Second

// Event — событие аудита: unix-время, имена полученных метрик
// и IP-адрес входящего запроса.
type Event struct {
	Timestamp int64    `json:"ts"`
	Metrics   []string `json:"metrics"`
	IPAddress string   `json:"ip_address"`
}

// Observer — приёмник событий аудита (файл, удалённый URL и т.п.).
type Observer interface {
	Update(Event) error
	Close() error
}

// Notifier рассылает события аудита подключённым наблюдателям из отдельной
// горутины, поэтому Notify не блокирует обработчик запроса. Состав
// наблюдателей фиксируется при создании и после него не меняется.
// Вызовы Notify и Close на nil-Notifier безопасны: так аудит отключается.
type Notifier struct {
	observers []Observer
	logger    *zap.SugaredLogger
	events    chan Event
	quit      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	closed    atomic.Bool
}

// NewNotifier создаёт нотификатор с указанными наблюдателями и запускает
// горутину рассылки событий. logger может быть nil — ошибки наблюдателей
// в этом случае не логируются.
func NewNotifier(logger *zap.SugaredLogger, observers ...Observer) *Notifier {
	n := &Notifier{
		observers: observers,
		logger:    logger,
		events:    make(chan Event, eventQueueSize),
		quit:      make(chan struct{}),
	}

	n.wg.Add(1)
	go n.run()

	return n
}

func (n *Notifier) run() {
	defer n.wg.Done()

	for {
		select {
		case event := <-n.events:
			n.dispatch(event)
		case <-n.quit:
			deadline := time.After(drainTimeout)
			for {
				select {
				case event := <-n.events:
					n.wg.Go(func() { n.dispatch(event) })
				case <-deadline:
					return
				default:
					return
				}
			}
		}
	}
}

func (n *Notifier) dispatch(event Event) {
	for _, o := range n.observers {
		if err := o.Update(event); err != nil && n.logger != nil {
			n.logger.Errorw("audit observer failed", "error", err)
		}
	}
}

// Notify ставит в очередь событие аудита об обновлении метрик metricNames
// клиентом ipAddress. При переполненной очереди событие отбрасывается
// с предупреждением в лог. После вызова Close событие отбрасывается
// с предупреждением в лог — вызывающий код должен остановить продюсеров
// до вызова Close.
func (n *Notifier) Notify(metricNames []string, ipAddress string) {
	if n == nil {
		return
	}

	if n.closed.Load() {
		if n.logger != nil {
			n.logger.Warnw("audit event dropped: notifier is closed",
				"metrics", metricNames, "ip_address", ipAddress)
		}
		return
	}

	event := Event{
		Timestamp: time.Now().Unix(),
		Metrics:   metricNames,
		IPAddress: ipAddress,
	}

	select {
	case n.events <- event:
	default:
		if n.logger != nil {
			n.logger.Warnw("audit event queue full, event dropped",
				"metrics", event.Metrics, "ip_address", event.IPAddress)
		}
	}
}

// Close завершает рассылку: устанавливает флаг закрытия (новые события
// отбрасываются), дренирует очередь не дольше drainTimeout, дожидается
// завершения горутины и закрывает наблюдателей, объединяя ошибки.
// Повторный вызов возвращает nil.
func (n *Notifier) Close() error {
	if n == nil {
		return nil
	}

	var err error
	n.closeOnce.Do(func() {
		n.closed.Store(true)
		close(n.quit)

		done := make(chan struct{})
		go func() {
			n.wg.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * drainTimeout):
		}

		var errs []error
		for _, o := range n.observers {
			if cerr := o.Close(); cerr != nil {
				errs = append(errs, cerr)
			}
		}
		err = errors.Join(errs...)
	})
	return err
}
