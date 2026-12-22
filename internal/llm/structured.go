package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

func (c *Client) GenerateJSON(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, operation string, result any) error {
	schema := structuredOutputSchema(systemPrompt)
	if schema == nil {
		return fmt.Errorf("%sのJSONスキーマがありません", operation)
	}
	_, err := c.generate(ctx, messages, systemPrompt, maxTokens, nil, TemperatureSystem, operation, schema, result)
	return err
}

func decodeGeneratedJSON(schema *provider.StructuredSchema, systemPrompt, content, functionCallResult string, result any) (string, error) {
	err := decodeJSONResult(schema, systemPrompt, content, result)
	if err != nil {
		if repaired := recoverMalformedFactArray(schema, functionCallResult, result); repaired != "" {
			return repaired, nil
		}
	}
	return content, err
}

func decodeJSONResult(schema *provider.StructuredSchema, systemPrompt, content string, result any) error {
	if header, body, ok := strings.Cut(strings.TrimSpace(content), "\n"); ok {
		switch strings.TrimSpace(header) {
		case "```json", "```":
			content, _ = strings.CutSuffix(body, "\n```")
		}
	}
	if systemPrompt == prompts.Messages.System.FactExtraction {
		return decodeFactJSONResult(schema, content, result)
	}
	decode := func(candidate string) error {
		switch systemPrompt {
		case prompts.Messages.System.FactQuery:
			candidate = normalizeSearchQuery(candidate)
		case prompts.Messages.System.IntentClassification:
			var intent struct {
				Intent model.IntentType `json:"intent"`
			}
			if json.Unmarshal([]byte(candidate), &intent) == nil && intent.Intent == model.IntentChat {
				chatSchema := *schema
				chatSchema.Required = []string{"intent"}
				return chatSchema.Decode(candidate, result)
			}
		}
		return schema.Decode(candidate, result)
	}
	err := decode(content)
	if err == nil {
		return nil
	}
	return repairJSONResult(schema, content, decode, err)
}

func repairJSONResult(schema *provider.StructuredSchema, content string, decode func(string) error, err error) error {
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		if schema.Type == "array" {
			if nested := repairDoubleArray(content); nested != strings.TrimSpace(content) && decode(nested) == nil {
				return nil
			}
		}
		return err
	}
	if repairJSON(content, decode) {
		return nil
	}
	return err
}

func structuredOutputSchema(systemPrompt string) *provider.StructuredSchema {
	switch systemPrompt {
	case prompts.Messages.System.FactExtraction:
		return arraySchema(objectSchema(
			map[string]*provider.StructuredSchema{
				"target":          stringSchema(),
				"target_username": stringSchema(),
				"author":          stringSchema(),
				"author_username": stringSchema(),
				"key":             stringSchema(),
				"value":           stringSchema(),
			},
			"key", "value",
		))
	case prompts.Messages.System.FactQuery:
		return objectSchema(
			map[string]*provider.StructuredSchema{
				"target_candidates": arraySchema(stringSchema()),
				"keys":              arraySchema(stringSchema()),
			},
			"keys",
		)
	case prompts.Messages.System.IntentClassification:
		intent := stringSchema()
		intent.Enum = []string{
			string(model.IntentChat),
			string(model.IntentImageGeneration),
			string(model.IntentAnalysis),
			string(model.IntentDailySummary),
			string(model.IntentFollowRequest),
		}
		return objectSchema(
			map[string]*provider.StructuredSchema{
				"intent":        intent,
				"image_prompt":  stringSchema(),
				"analysis_urls": arraySchema(stringSchema()),
				"target_date":   stringSchema(),
			},
			"intent", "image_prompt", "analysis_urls", "target_date",
		)
	case prompts.Messages.System.ImageGeneration:
		return objectSchema(
			map[string]*provider.StructuredSchema{"svg": stringSchema()},
			"svg",
		)
	default:
		return nil
	}
}

func stringSchema() *provider.StructuredSchema {
	return &provider.StructuredSchema{Type: "string"}
}

func arraySchema(items *provider.StructuredSchema) *provider.StructuredSchema {
	return &provider.StructuredSchema{Type: "array", Items: items}
}

func objectSchema(properties map[string]*provider.StructuredSchema, required ...string) *provider.StructuredSchema {
	return &provider.StructuredSchema{
		Type:       "object",
		Properties: properties,
		Required:   required,
	}
}
