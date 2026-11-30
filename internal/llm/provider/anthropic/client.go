package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type Client struct {
	client anthropic.Client
	config *config.Config
}

var errProviderUnavailable = errors.New("provider_unavailable")

func NewClient(cfg *config.Config) provider.Provider {
	httpClient := &http.Client{
		Transport: &provider.PayloadCaptureTransport{
			Base: http.DefaultTransport,
		},
		Timeout: 60 * time.Second,
	}

	opts := []option.RequestOption{
		option.WithHeader("Authorization", "Bearer "+cfg.AnthropicAuthToken),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	}
	if cfg.AnthropicBaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.AnthropicBaseURL))
	}
	return &Client{
		client: anthropic.NewClient(opts...),
		config: cfg,
	}
}

func (c *Client) GenerateContent(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error) {
	params := anthropic.MessageNewParams{
		Model:       anthropic.Model(c.config.AnthropicModel),
		MaxTokens:   maxTokens,
		Messages:    convertMessages(messages, images),
		Temperature: anthropic.Float(temperature),
	}

	if systemPrompt != "" {
		params.System = []anthropic.TextBlockParam{
			{Type: "text", Text: systemPrompt},
		}
	}

	msg, payload, err := c.sendMessage(ctx, params)
	if err != nil {
		return "", payload, err
	}

	return extractResponseText(msg), payload, nil
}

func (c *Client) sendMessage(ctx context.Context, params anthropic.MessageNewParams) (*anthropic.Message, string, error) {
	pc := &provider.PayloadCapture{}
	ctx = context.WithValue(ctx, provider.CaptureKey, pc)
	msg, err := c.client.Messages.New(ctx, params)
	payload := string(pc.Body)
	if err != nil {
		return nil, payload, c.classifyZAIError(err)
	}
	if msg.Type == "error" {
		return nil, payload, messageResponseError(msg.RawJSON())
	}
	return msg, payload, nil
}

func messageResponseError(body string) error {
	var response struct {
		Error struct {
			ErrorType string `json:"error_type"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &response) == nil && response.Error.ErrorType == "provider_unavailable" {
		return fmt.Errorf("%w\n応答JSON: %s", errProviderUnavailable, body)
	}
	return fmt.Errorf("APIエラー\n応答JSON: %s", body)
}

func (c *Client) IsRetryable(err error) bool {
	if errors.Is(err, errProviderUnavailable) {
		return true
	}
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		return aerr.StatusCode >= http.StatusInternalServerError
	}
	return false
}

func (c *Client) IsBadRequest(err error) bool {
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		return aerr.StatusCode == http.StatusBadRequest
	}
	return false
}

func (c *Client) IsRateLimited(err error) bool {
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		return aerr.StatusCode == http.StatusTooManyRequests
	}
	return false
}

func extractResponseText(msg *anthropic.Message) string {
	for _, content := range msg.Content {
		if content.Text != "" {
			return content.Text
		}
	}
	return ""
}

func convertMessages(messages []model.Message, currentImages []model.Image) []anthropic.MessageParam {
	result := make([]anthropic.MessageParam, len(messages))
	for i, msg := range messages {
		if msg.Role == model.RoleAssistant {
			result[i] = anthropic.NewAssistantMessage(anthropic.NewTextBlock(msg.Content))
		} else {
			if i == len(messages)-1 && len(currentImages) > 0 {
				content := []anthropic.ContentBlockParamUnion{
					anthropic.NewTextBlock(msg.Content),
				}
				for _, img := range currentImages {
					content = append(content, anthropic.NewImageBlockBase64(img.MediaType, img.Data))
				}
				result[i] = anthropic.NewUserMessage(content...)
			} else {
				result[i] = anthropic.NewUserMessage(anthropic.NewTextBlock(msg.Content))
			}
		}
	}
	return result
}
