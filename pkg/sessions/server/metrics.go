package server

import (
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics are the collectors the server owns. All methods accept a nil *Metrics.
type Metrics struct {
	Rejected      *prometheus.CounterVec
	FollowStreams prometheus.Gauge
}

func NewMetrics() *Metrics {
	return &Metrics{
		Rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_rejected_total",
			Help: "API requests answered with an error, by §7.2 code.",
		}, []string{"reason"}),
		FollowStreams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_follow_streams",
			Help: "Open FollowSession streams.",
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.Rejected, m.FollowStreams} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

func (m *Metrics) follows(delta float64) {
	if m != nil {
		m.FollowStreams.Add(delta)
	}
}

func (m *Metrics) rejected(code string) {
	if m != nil {
		m.Rejected.WithLabelValues(code).Inc()
	}
}

func slogLevel(status int) slog.Level {
	switch {
	case status >= 500:
		return slog.LevelWarn
	case status >= 400:
		return slog.LevelInfo
	}
	return slog.LevelDebug
}
