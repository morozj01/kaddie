package queue

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/session"
)

// Metrics are the run collectors of Session Store §16.1. All methods accept a
// nil *Metrics.
type Metrics struct {
	Sessions   *prometheus.CounterVec
	Runs       *prometheus.CounterVec
	RunsActive prometheus.Gauge
	QueueDepth prometheus.Gauge
	ClaimWait  prometheus.Histogram
}

func NewMetrics() *Metrics {
	return &Metrics{
		Sessions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_sessions_total",
			Help: "StartSession calls, by source (Human, Trigger) and outcome (Started, Replayed, Refused).",
		}, []string{"source", "outcome"}),
		Runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_runs_total",
			Help: "Runs that ended, by outcome and reason code.",
		}, []string{"outcome", "reason"}),
		RunsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_runs_active",
			Help: "Runs that are Claimed or Running.",
		}),
		QueueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_queue_depth",
			Help: "Runs waiting to be claimed.",
		}),
		ClaimWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kaddie_sessions_claim_wait_seconds",
			Help:    "Time a ClaimRun waited before it returned a run.",
			Buckets: []float64{0.01, 0.05, 0.25, 1, 5, 15, 30},
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.Sessions, m.Runs, m.RunsActive, m.QueueDepth, m.ClaimWait} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// Outcomes of kaddie_sessions_sessions_total.
const (
	sessionStarted  = "Started"
	sessionReplayed = "Replayed"
	sessionRefused  = "Refused"
)

func (m *Metrics) session(source session.Source, outcome string) {
	if m != nil && source.Valid() {
		m.Sessions.WithLabelValues(string(source), outcome).Inc()
	}
}

func (m *Metrics) run(outcome session.Outcome, reason string) {
	if m != nil {
		m.Runs.WithLabelValues(string(outcome), reason).Inc()
	}
}

func (m *Metrics) gauges(active, depth int) {
	if m != nil {
		m.RunsActive.Set(float64(active))
		m.QueueDepth.Set(float64(depth))
	}
}

func (m *Metrics) claimWait(d time.Duration) {
	if m != nil {
		m.ClaimWait.Observe(d.Seconds())
	}
}
