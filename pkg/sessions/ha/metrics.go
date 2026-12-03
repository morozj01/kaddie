package ha

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the HA collectors of Session Store §16.1. All methods accept a
// nil *Metrics.
type Metrics struct {
	Leader      prometheus.Gauge
	Transitions prometheus.Counter
}

func NewMetrics() *Metrics {
	return &Metrics{
		Leader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_leader",
			Help: "1 on the replica that holds the lease.",
		}),
		Transitions: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_sessions_leader_transitions_total",
			Help: "Changes of the observed leader.",
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.Leader, m.Transitions} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

func (m *Metrics) leader(on bool) {
	if m == nil {
		return
	}
	v := 0.0
	if on {
		v = 1
	}
	m.Leader.Set(v)
}

func (m *Metrics) transition() {
	if m != nil {
		m.Transitions.Inc()
	}
}
