package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"

	anthropic "github.com/anthropics/anthropic-sdk-go"
)

const structuredResultToolName = "submit_json_result"

func (c *Client) SupportsStructuredOutput() bool {
	return c.config.AnthropicBaseURL != zAIAnthropicBaseURL
}

func (c *Client) GenerateStructuredContent(ctx context.Context, modelID string, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64, schema *provider.StructuredSchema) (string, string, error) {
	params := anthropic.MessageNewParams{
		Model:       anthropic.Model(modelID),
		MaxTokens:   maxTokens,
		Messages:    convertMessages(messages, images),
		Temperature: anthropic.Float(temperature),
		Tools: []anthropic.ToolUnionParam{
			{
				OfTool: &anthropic.ToolParam{
					Name:        structuredResultToolName,
					Description: anthropic.String("Return the requested structured result in the result field."),
					InputSchema: anthropic.ToolInputSchemaParam{
						Properties: map[string]any{"result": schema},
						Required:   []string{"result"},
					},
				},
			},
		},
		ToolChoice: anthropic.ToolChoiceUnionParam{
			OfTool: &anthropic.ToolChoiceToolParam{Name: structuredResultToolName},
		},
	}
	if systemPrompt != "" {
		params.System = []anthropic.TextBlockParam{{Type: "text", Text: systemPrompt}}
	}

	msg, payload, err := c.sendMessage(ctx, params)
	if err != nil {
		return "", payload, err
	}

	result, err := extractStructuredResult(msg)
	if err != nil {
		if msg.StopReason == anthropic.StopReasonMaxTokens && len(msg.Content) == 0 {
			err = fmt.Errorf("%w: %w", provider.ErrToolCallOutputLimit, err)
		}
		if schema.Type == "array" && msg.StopReason == anthropic.StopReasonEndTurn && len(msg.Content) == 1 && msg.Content[0].Type == "text" {
			result = msg.Content[0].Text
			err = fmt.Errorf("%w: %w", provider.ErrTextInsteadOfToolCall, err)
		}
		return result, payload, fmt.Errorf("%w\n応答JSON: %s", err, msg.RawJSON())
	}
	return result, payload, nil
}

func extractStructuredResult(msg *anthropic.Message) (string, error) {
	for _, content := range msg.Content {
		if content.Name != structuredResultToolName {
			continue
		}

		var input struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(content.Input, &input); err != nil {
			return "", fmt.Errorf("%w: decode structured tool input: %v", provider.ErrInvalidStructuredOutput, err)
		}
		if len(input.Result) == 0 || bytes.Equal(bytes.TrimSpace(input.Result), []byte("null")) {
			return "", fmt.Errorf("%w: tool returned no result", provider.ErrInvalidStructuredOutput)
		}
		return string(input.Result), nil
	}
	return "", fmt.Errorf("%w: tool call was not returned", provider.ErrInvalidStructuredOutput)
}
