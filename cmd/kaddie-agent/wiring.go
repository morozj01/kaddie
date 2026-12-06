package main

import (
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/agent"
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
// cfg.ToolsTokenFile and cfg.CAFile. The client lands with T5.3.
func newToolsClient(cfg Config) (agent.Tools, error) {
	_ = cfg
	return nil, errors.New("kaddie-tools client not wired")
}
