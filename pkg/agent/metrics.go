package agent

import "github.com/prometheus/client_golang/prometheus"

// Metrics are kaddie-agent's Prometheus metrics (base §9.5). The proposal
// metrics arrive with the propose relay. A nil *Metrics records nothing.
type Metrics struct {
	Sessions    *prometheus.CounterVec
	LLMRequests *prometheus.CounterVec
	LLMTokens   *prometheus.CounterVec
	ToolCalls   *prometheus.CounterVec
	Mode        *prometheus.GaugeVec
}

// NewMetrics registers the metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Sessions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_sessions_total", Help: "Runs the agent ended, by outcome (Completed, Failed, Aborted) or abandoned.",
		}, []string{"outcome"}),
		LLMRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_llm_requests_total", Help: "LLM calls, by outcome (ok, error).",
		}, []string{"outcome"}),
		LLMTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_llm_tokens_total", Help: "Provider-reported LLM tokens, by direction (input, output).",
		}, []string{"direction"}),
		ToolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_tool_calls_total", Help: "Tool calls, by tool and outcome (Ok, Error, Refused, Interrupted).",
		}, []string{"tool", "outcome"}),
		Mode: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_control_mode", Help: "1 for the control mode kaddie-tools last reported.",
		}, []string{"mode"}),
	}
	reg.MustRegister(m.Sessions, m.LLMRequests, m.LLMTokens, m.ToolCalls, m.Mode)
	return m
}

func (m *Metrics) session(outcome string) {
	if m != nil {
		m.Sessions.WithLabelValues(outcome).Inc()
	}
}

func (m *Metrics) llm(outcome string, in, out int64) {
	if m == nil {
		return
	}
	m.LLMRequests.WithLabelValues(outcome).Inc()
	m.LLMTokens.WithLabelValues("input").Add(float64(in))
	m.LLMTokens.WithLabelValues("output").Add(float64(out))
}

// tool records a call; tool is "unknown" for a name the catalog doesn't have,
// so a model can't mint label values.
func (m *Metrics) tool(tool, outcome string) {
	if m != nil {
		m.ToolCalls.WithLabelValues(tool, outcome).Inc()
	}
}

func (m *Metrics) mode(mode string) {
	if m == nil {
		return
	}
	m.Mode.Reset()
	m.Mode.WithLabelValues(mode).Set(1)
}
