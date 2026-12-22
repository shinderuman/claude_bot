package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

type extractedFactsResult struct{ facts *[]model.Fact }

func (c *Client) GenerateExtractedFacts(ctx context.Context, messages []model.Message, maxTokens int64, operation string, facts *[]model.Fact) error {
	return c.GenerateJSON(ctx, messages, prompts.Messages.System.FactExtraction, maxTokens, operation, extractedFactsResult{facts: facts})
}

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
		if extracted, ok := result.(extractedFactsResult); ok {
			result = extracted.facts
		}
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
	decode := func(candidate string) error {
		if extracted, ok := result.(extractedFactsResult); ok {
			return decodeExtractedFacts(schema, candidate, extracted.facts)
		}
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
	if systemPrompt == prompts.Messages.System.FactExtraction {
		if flattened := flattenFactGroups(content, schema.Items); flattened != content && decode(flattened) == nil {
			return nil
		}
	}
	err := decode(content)
	if err == nil {
		return nil
	}

	if schema.Type == "array" {
		if repaired := repairJSONArray(content); repaired != "" && repaired != content && decode(repaired) == nil {
			return nil
		}
	}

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

func decodeExtractedFacts(schema *provider.StructuredSchema, content string, destination *[]model.Fact) error {
	validation, item := *schema, *schema.Items
	item.Required = nil
	validation.Items = &item
	var items []json.RawMessage
	if err := validation.Decode(content, &items); err != nil {
		return err
	}
	facts := make([]model.Fact, 0, len(items))
	for _, raw := range items {
		var fact model.Fact
		if err := json.Unmarshal(raw, &fact); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrInvalidStructuredOutput, err)
		}
		if fact.HasKeyAndValue() {
			facts = append(facts, fact)
		} else {
			facts = append(facts, extractFactCategories(raw, fact, item.Properties)...)
		}
	}
	if len(items) > 0 && len(facts) == 0 {
		return fmt.Errorf("%w: 有効なファクトがない", provider.ErrInvalidStructuredOutput)
	}
	*destination = facts
	return nil
}

func extractFactCategories(raw json.RawMessage, fact model.Fact, properties map[string]*provider.StructuredSchema) []model.Fact {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	categories := []string{"preference", "attribute", "occupation", "location", "possession", "experience", "news", "release", "knowledge", "event", "product"}
	var facts []model.Fact
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || key == "key" || key == "value" {
			return nil
		}
		var rawValue json.RawMessage
		if err := decoder.Decode(&rawValue); err != nil {
			return nil
		}
		if _, ok := properties[key]; ok {
			continue
		}
		if !slices.Contains(categories, key) {
			return nil
		}
		var value string
		if json.Unmarshal(rawValue, &value) != nil {
			return nil
		}
		fact.Key, fact.Value = key, value
		if fact.HasKeyAndValue() {
			facts = append(facts, fact)
		}
	}
	return facts
}

func flattenFactGroups(content string, schema *provider.StructuredSchema) string {
	var items []json.RawMessage
	if json.Unmarshal([]byte(content), &items) != nil {
		return content
	}
	var facts []json.RawMessage
	changed := false
	for _, raw := range items {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return content
		}
		if fields["facts"] == nil {
			facts = append(facts, raw)
			continue
		}
		group := flattenFactGroup(fields, schema)
		if len(group) == 0 {
			return content
		}
		facts = append(facts, group...)
		changed = true
	}
	if !changed {
		return content
	}
	data, err := json.Marshal(facts)
	if err != nil {
		return content
	}
	return string(data)
}

func flattenFactGroup(fields map[string]json.RawMessage, schema *provider.StructuredSchema) []json.RawMessage {
	var children []map[string]json.RawMessage
	if json.Unmarshal(fields["facts"], &children) != nil {
		return nil
	}
	delete(fields, "facts")
	for key := range fields {
		if key == "key" || key == "value" || schema.Properties[key] == nil {
			return nil
		}
	}
	var facts []json.RawMessage
	for _, child := range children {
		if child == nil {
			return nil
		}
		for key := range child {
			if schema.Properties[key] == nil {
				return nil
			}
		}
		for key, value := range fields {
			if existing, ok := child[key]; ok && !bytes.Equal(existing, value) {
				return nil
			}
			child[key] = value
		}
		data, err := json.Marshal(child)
		var fact model.Fact
		if err != nil || schema.Decode(string(data), &fact) != nil || !fact.HasKeyAndValue() {
			return nil
		}
		facts = append(facts, data)
	}
	return facts
}

func normalizeSearchQuery(content string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &fields) != nil {
		return content
	}
	changed := false
	for _, key := range []string{"keys", "target_candidates"} {
		if value := fields[key]; len(value) > 0 && value[0] == '"' {
			fields[key] = json.RawMessage("[" + string(value) + "]")
			changed = true
		}
	}
	if !changed {
		return content
	}
	normalized, _ := json.Marshal(fields)
	return string(normalized)
}

const jsonWhitespace = " \t\r\n"

func recoverMalformedFactArray(schema *provider.StructuredSchema, content string, result any) string {
	destination, ok := result.(*[]model.Fact)
	if !ok || content == "" {
		return ""
	}
	repaired := repairJSONArray(content)
	var facts []model.Fact
	if repaired == "" || schema.Decode(repaired, &facts) != nil {
		return ""
	}
	for _, fact := range facts {
		if !fact.HasKeyAndValue() {
			return ""
		}
	}
	*destination = facts
	return repaired
}

func repairJSONArray(content string) string {
	content = strings.TrimLeft(content, jsonWhitespace)
	rest, ok := strings.CutPrefix(content, "[")
	if !ok {
		objects := strings.TrimLeft(strings.TrimPrefix(content, "submit"), jsonWhitespace)
		if strings.HasPrefix(objects, "{") {
			return "[" + objects + "]"
		}
		return ""
	}
	var repaired strings.Builder
	repaired.WriteByte('[')
	var item json.RawMessage
	for {
		rest = repairArrayObjectStart(strings.TrimLeft(rest, jsonWhitespace))
		decoder := json.NewDecoder(strings.NewReader(rest))
		if err := decoder.Decode(&item); err != nil {
			if repaired.Len() > 1 && (err == io.EOF || err == io.ErrUnexpectedEOF) {
				break
			}
			return ""
		}
		if item[0] != '{' {
			return ""
		}
		if repaired.Len() > 1 {
			repaired.WriteByte(',')
		}
		repaired.Write(item)
		rest = strings.TrimLeft(rest[decoder.InputOffset():], jsonWhitespace)
		if rest == "" || rest == "]" || rest == "}]" {
			break
		}
		switch {
		case strings.HasPrefix(rest, ","):
			rest = rest[1:]
		case strings.HasPrefix(rest, "，"):
			rest = rest[len("，"):]
		default:
			return ""
		}
	}
	repaired.WriteByte(']')
	return repaired.String()
}

func repairArrayObjectStart(content string) string {
	switch {
	case strings.HasPrefix(content, `{"{"target"`):
		return content[2:]
	case strings.HasPrefix(content, `"{"target"`):
		return content[1:]
	case strings.HasPrefix(content, `"`):
		key := reStringLiterals.FindStringIndex(content)
		if key != nil && key[0] == 0 && strings.HasPrefix(strings.TrimLeft(content[key[1]:], jsonWhitespace), ":") {
			return "{" + content
		}
	}
	return reMissingOpeningKeyQuote.ReplaceAllString(content, `$1"$2:`)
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
