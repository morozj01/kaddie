package journal

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

// Metrics are the write-path collectors of Session Store §16.1. All methods
// accept a nil *Metrics.
type Metrics struct {
	StoreOps          *prometheus.CounterVec
	StoreLatency      *prometheus.HistogramVec
	IntegrityFailures prometheus.Counter
	Unsynced          prometheus.Gauge
}

func NewMetrics() *Metrics {
	return &Metrics{
		StoreOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_store_ops_total",
			Help: "Store calls by operation and outcome.",
		}, []string{"op", "outcome"}),
		StoreLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kaddie_sessions_store_latency_seconds",
			Help:    "Store call latency by operation.",
			Buckets: prometheus.DefBuckets,
		}, []string{"op"}),
		IntegrityFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_sessions_integrity_failures_total",
			Help: "Sessions found with a broken hash chain.",
		}),
		Unsynced: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_unsynced_sessions",
			Help: "Sessions whose last append has an unknown outcome.",
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.StoreOps, m.StoreLatency, m.IntegrityFailures, m.Unsynced} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

func (m *Metrics) observe(op string, err error, d time.Duration) {
	if m == nil {
		return
	}
	outcome := "ok"
	switch {
	case err == nil:
	case errors.Is(err, sessionstore.ErrConflict):
		outcome = "conflict"
	default:
		outcome = "error"
	}
	m.StoreOps.WithLabelValues(op, outcome).Inc()
	m.StoreLatency.WithLabelValues(op).Observe(d.Seconds())
}

func (m *Metrics) integrity() {
	if m != nil {
		m.IntegrityFailures.Inc()
	}
}

func (m *Metrics) unsynced(delta float64) {
	if m != nil {
		m.Unsynced.Add(delta)
	}
}

func (j *Journal) timed(op string, fn func() error) error {
	start := time.Now()
	err := fn()
	j.cfg.Metrics.observe(op, err, time.Since(start))
	return err
}
