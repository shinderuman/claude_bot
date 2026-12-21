package llm

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm/provider"
	"claude_bot/internal/llm/provider/anthropic"
	"claude_bot/internal/llm/provider/gemini"
	"claude_bot/internal/llm/provider/openai"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

const (
	TemperatureSystem = 0.0
	ModelKeywordGemma = "gemma"
)

type Client struct {
	provider  provider.Provider
	config    *config.Config
	semaphore chan struct{}
	modelID   atomic.Pointer[string]

	rateLimitMu                 sync.Mutex
	lastRateLimitNotif          time.Time
	lastTemporaryRateLimitNotif time.Time
}

func NewClient(cfg *config.Config) (*Client, error) {
	if cfg.LLMMaxConcurrency <= 0 || cfg.LLMMaxRetries < 0 {
		return nil, fmt.Errorf("LLM_MAX_CONCURRENCY は1以上、LLM_MAX_RETRIES は0以上を指定してください")
	}
	var p provider.Provider
	var err error

	switch cfg.LLMProvider {
	case config.LLMProviderClaude:
		p = anthropic.NewClient(cfg)
	case config.LLMProviderGemini:
		p, err = gemini.NewClient(cfg)
	case config.LLMProviderOpenAI:
		p, err = openai.NewClient(cfg)
	default:
		return nil, fmt.Errorf("エラー: 未知のプロバイダー '%s' が指定されました。'%s'、'%s' または '%s' を指定してください。",
			cfg.LLMProvider, config.LLMProviderClaude, config.LLMProviderGemini, config.LLMProviderOpenAI)
	}

	if err != nil {
		return nil, err
	}
	return &Client{
		provider:  p,
		config:    cfg,
		semaphore: make(chan struct{}, cfg.LLMMaxConcurrency),
	}, nil
}

func (c *Client) ModelID() string {
	if id := c.modelID.Load(); id != nil {
		return *id
	}
	return c.config.ModelID()
}

func (c *Client) SetModelID(id string) {
	c.modelID.Store(&id)
}

func (c *Client) GenerateResponse(ctx context.Context, session *model.Session, conversation *model.Conversation, relevantFacts, botProfile string, currentImages []model.Image) string {
	var sessionSummary string
	if session != nil {
		sessionSummary = session.Summary
	}
	systemPrompt := prompts.BuildSystemPrompt(c.config, sessionSummary, relevantFacts, botProfile, true, c.config.CharacterPriority)

	return c.GenerateText(ctx, conversation.Messages, systemPrompt, c.config.MaxResponseTokens, currentImages, c.config.LLMTemperature, "返信生成")
}

func (c *Client) GenerateSummary(ctx context.Context, messages []model.Message, summary string) string {
	systemPrompt := prompts.BuildSystemPrompt(c.config, summary, "", "", false, 0.0)
	return c.GenerateText(ctx, messages, systemPrompt, c.config.MaxSummaryTokens, nil, TemperatureSystem, "会話要約生成")
}

func (c *Client) GenerateAutoPost(ctx context.Context, prompt string) string {
	systemPrompt := prompts.BuildAutoPostSystemPrompt(c.config)
	messages := []model.Message{{Role: model.RoleUser, Content: prompt}}
	return c.GenerateText(ctx, messages, systemPrompt, int64(c.config.MaxPostChars), nil, c.config.LLMTemperature, "自動投稿文生成")
}

func (c *Client) GenerateText(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64, operation string) string {
	content, err := c.generate(ctx, messages, systemPrompt, maxTokens, currentImages, temperature, operation, nil, nil)
	if err != nil {
		log.Printf("%s失敗: %v", operation, err)
	}
	return content
}

func (c *Client) generate(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64, operation string, schema *provider.StructuredSchema, result any) (string, error) {
	select {
	case c.semaphore <- struct{}{}:
		defer func() { <-c.semaphore }()
	case <-ctx.Done():
		return "", fmt.Errorf("待機中のLLMリクエスト取消: %w", ctx.Err())
	}

	modelID := c.ModelID()
	msgs, sysPrompt := c.adjustForGemma(modelID, messages, systemPrompt)
	useTools := schema != nil && c.provider.SupportsStructuredOutput()
	var functionCallErr error
	var functionCallResult string
	content, payload, err := c.executeWithRetry(ctx, operation, func() (string, string, error) {
		if useTools {
			content, payload, err := c.provider.GenerateStructuredContent(ctx, modelID, msgs, sysPrompt, maxTokens, currentImages, temperature, schema)
			if errors.Is(err, provider.ErrTextInsteadOfToolCall) {
				functionCallErr = err
				return content, payload, nil
			}
			if !errors.Is(err, provider.ErrMalformedFunctionCall) && !errors.Is(err, provider.ErrToolCallOutputLimit) {
				return content, payload, err
			}
			functionCallErr = err
			functionCallResult = content
			useTools = false
		}
		return c.provider.GenerateContent(ctx, modelID, msgs, sysPrompt, maxTokens, currentImages, temperature)
	})
	if err == nil && schema != nil {
		content, err = decodeGeneratedJSON(schema, systemPrompt, content, functionCallResult, result)
		if err != nil && content != "" {
			err = fmt.Errorf("%w\nJSON: %s", err, content)
		}
	}
	if err != nil {
		switch {
		case errors.Is(functionCallErr, provider.ErrTextInsteadOfToolCall):
			err = fmt.Errorf("%v\nテキスト応答の検証失敗: %w", functionCallErr, err)
		case functionCallErr != nil:
			err = fmt.Errorf("%v\n通常生成失敗: %w", functionCallErr, err)
		}
		c.notifyGenerationError(operation, err, payload)
	}
	return content, err
}

func (c *Client) adjustForGemma(modelID string, messages []model.Message, systemPrompt string) ([]model.Message, string) {
	if !c.shouldApplyGemmaWorkaround(modelID, messages, systemPrompt) {
		return messages, systemPrompt
	}

	newMessages := make([]model.Message, len(messages))
	copy(newMessages, messages)
	newMessages[0].Content = prompts.BuildGemmaWrapperPrompt(systemPrompt, messages[0].Content)
	return newMessages, ""
}

func (c *Client) shouldApplyGemmaWorkaround(modelID string, messages []model.Message, systemPrompt string) bool {
	if c.config.LLMProvider != config.LLMProviderClaude {
		return false
	}
	if !strings.Contains(strings.ToLower(modelID), ModelKeywordGemma) {
		return false
	}
	if systemPrompt == "" {
		return false
	}
	if len(messages) == 0 {
		return false
	}
	if messages[0].Role != model.RoleUser && messages[0].Role != "" {
		return false
	}
	return true
}
