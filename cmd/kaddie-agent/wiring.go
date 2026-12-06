package main

import (
	"fmt"

	"github.com/morozj01/kaddie/pkg/agent"
	agenttools "github.com/morozj01/kaddie/pkg/agent/tools"
	"github.com/morozj01/kaddie/pkg/llm"
	"github.com/morozj01/kaddie/pkg/llm/anthropic"
)

// newProvider selects the LLM adapter by llm.provider.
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

// newToolsClient builds the kaddie-tools client from cfg.Endpoints.Tools,
// cfg.ToolsTokenFile and cfg.CAFile.
func newToolsClient(cfg Config) (agent.Tools, error) {
	return agenttools.New(agenttools.Config{Endpoint: cfg.Endpoints.Tools, TokenFile: cfg.ToolsTokenFile, CAFile: cfg.CAFile})
}
