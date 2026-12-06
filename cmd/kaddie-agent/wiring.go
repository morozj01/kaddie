package main

import (
	"errors"

	"github.com/morozj01/kaddie/pkg/agent"
	"github.com/morozj01/kaddie/pkg/llm"
)

// newProvider selects the LLM adapter by llm.provider. No adapter is wired
// yet; the Anthropic adapter lands with T5.1.
func newProvider(cfg Config) (llm.Provider, error) {
	_ = cfg
	return nil, errors.New("provider not wired")
}

// newToolsClient builds the kaddie-tools client from cfg.Endpoints.Tools,
// cfg.ToolsTokenFile and cfg.CAFile. The client lands with T5.3.
func newToolsClient(cfg Config) (agent.Tools, error) {
	_ = cfg
	return nil, errors.New("kaddie-tools client not wired")
}
