package ai

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// DefaultOpenAIModel is the model used when none is configured.
const DefaultOpenAIModel = "gpt-6-luna"

// openAIAPIURL matches OpenAI's own API: https://api.openai.com/v1 or a
// data residency region such as https://eu.api.openai.com/v1. The store
// migrations that move ai.model off gpt-4o use the same rule.
var openAIAPIURL = regexp.MustCompile(`^https://([a-z0-9-]+\.)?api\.openai\.com/v1/?$`)

// reasoningModelPrefixes start the names of OpenAI's reasoning models.
var reasoningModelPrefixes = []string{"gpt-5", "gpt-6", "o1", "o3", "o4"}

// openaiProvider is the OpenAI (and OpenAI-compatible) transport. It supports
// a custom BaseURL for compatible endpoints.
type openaiProvider struct {
	client *openAIClient
	// officialAPI is true when the base URL is OpenAI's own API.
	officialAPI bool
	logger      *slog.Logger
}

// newOpenAIProvider builds an openaiProvider from config. An API key is
// required; BaseURL is optional (used for OpenAI-compatible endpoints).
func newOpenAIProvider(cfg ProviderConfig, logger *slog.Logger) (*openaiProvider, error) {
	client, err := newOpenAIClient(cfg.BaseURL, cfg.APIKey)
	if err != nil {
		return nil, err
	}
	if cfg.BaseURL != "" {
		logger.Debug("using custom OpenAI base URL", "base_url", cfg.BaseURL)
	}
	return &openaiProvider{
		client:      client,
		officialAPI: cfg.BaseURL == "" || openAIAPIURL.MatchString(cfg.BaseURL),
		logger:      logger.With("component", "openai_provider"),
	}, nil
}

// Name implements Provider.
func (p *openaiProvider) Name() string { return ProviderOpenAI }

// Complete implements Provider using a single chat completion.
func (p *openaiProvider) Complete(ctx context.Context, req CompletionRequest) (string, error) {
	effort := p.reasoningEffort(req)
	temperature := req.Temperature
	if effort != "" && effort != "none" {
		// OpenAI's reasoning models do not take sampling parameters.
		temperature = 0
	}
	text, err := p.client.complete(ctx, openAIChatRequest{
		Model: req.Model,
		Messages: []openAIMessage{
			{Role: "system", Content: req.System},
			{Role: "user", Content: req.User},
		},
		MaxCompletionTokens: req.MaxTokens,
		Temperature:         temperature,
		ReasoningEffort:     effort,
	})
	if err != nil {
		return "", fmt.Errorf("OpenAI API error: %w", err)
	}
	return text, nil
}

// reasoningEffort returns the effort to send. A configured effort goes only
// to a reasoning model, since other models reject the parameter. Without
// one, the default model on OpenAI's API gets "none", so it answers without
// reasoning, as gpt-4o did, and keeps the temperature. Everything else gets
// no effort, as before Logchef sent one.
func (p *openaiProvider) reasoningEffort(req CompletionRequest) string {
	if req.ReasoningEffort != "" {
		if isReasoningModel(req.Model) {
			return req.ReasoningEffort
		}
		return ""
	}
	if p.officialAPI && req.Model == DefaultOpenAIModel {
		return "none"
	}
	return ""
}

// isReasoningModel reports whether model is one of OpenAI's reasoning
// models. A router prefix such as OpenRouter's "openai/" is ignored.
func isReasoningModel(model string) bool {
	name := strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	for _, prefix := range reasoningModelPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
