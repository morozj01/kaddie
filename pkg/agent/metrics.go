package agent

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// Metrics are kaddie-agent's Prometheus metrics (base §9.5). A nil *Metrics
// records nothing.
type Metrics struct {
	Sessions          *prometheus.CounterVec
	LLMRequests       *prometheus.CounterVec
	LLMTokens         *prometheus.CounterVec
	ToolCalls         *prometheus.CounterVec
	Mode              *prometheus.GaugeVec
	Proposals         *prometheus.CounterVec
	ProposalsRefused  *prometheus.CounterVec
	ProposalsHighRisk *prometheus.CounterVec
}

// NewRegistry is the registry kaddie-agent serves: the Go and process
// collectors and the agent's own.
func NewRegistry() (*prometheus.Registry, *Metrics) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return reg, NewMetrics(reg)
}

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
		Proposals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_proposals_total", Help: "Proposal calls, by outcome (Created, Refused, Error).",
		}, []string{"outcome"}),
		ProposalsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_proposals_refused_total", Help: "Proposals refused, by reason: kaddie-tools' (Duplicate, RiskExplanationRequired, ...) or ProposalBudget.",
		}, []string{"reason"}),
		ProposalsHighRisk: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_proposals_high_risk_total", Help: "Proposals created with findings, by the first finding's reason code.",
		}, []string{"reason"}),
		Mode: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_control_mode", Help: "1 for the control mode kaddie-tools last reported.",
		}, []string{"mode"}),
	}
	reg.MustRegister(m.Sessions, m.LLMRequests, m.LLMTokens, m.ToolCalls, m.Mode, m.Proposals, m.ProposalsRefused, m.ProposalsHighRisk)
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

func (m *Metrics) proposal(outcome, reason string) {
	if m == nil {
		return
	}
	m.Proposals.WithLabelValues(outcome).Inc()
	if reason != "" {
		m.ProposalsRefused.WithLabelValues(reason).Inc()
	}
}

func (m *Metrics) highRisk(reason string) {
	if m != nil && reason != "" {
		m.ProposalsHighRisk.WithLabelValues(reason).Inc()
	}
}

func (m *Metrics) proposalFailed(err error) {
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		m.proposal("Refused", apiErr.Reason)
		return
	}
	m.proposal("Error", "")
}
