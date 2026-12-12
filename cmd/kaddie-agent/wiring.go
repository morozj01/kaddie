package main

import (
	"fmt"

	"github.com/kaddieorg/kaddie/pkg/agent"
	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/anthropic"
)

func newProvider(cfg Config) (llm.Provider, error) {
	switch cfg.LLM.Provider {
	case anthropic.Name:
		return anthropic.New(anthropic.Config{
			Provider:        cfg.LLM.Provider,
			Endpoint:        cfg.LLM.Endpoint,
			Model:           cfg.LLM.Model,
			CredentialsFile: cfg.LLM.KeyFile,
			MaxOutputTokens: cfg.LLM.MaxOutputTokens,
			Timeout:         cfg.LLM.Timeout,
		})
	default:
		return nil, fmt.Errorf("llm.provider %q: the supported provider is %q", cfg.LLM.Provider, anthropic.Name)
	}
}

func newToolsClient(cfg Config) (agent.Tools, error) {
	return agenttools.New(agenttools.Config{Endpoint: cfg.Endpoints.Tools, TokenFile: cfg.ToolsTokenFile, CAFile: cfg.CAFile})
}
