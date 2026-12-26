package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

var reMissingOpeningKeyQuote = regexp.MustCompile(`^(\{\s*)([a-zA-Z0-9_]+")\s*:`)

type extractedFactsResult struct{ facts *[]model.Fact }

func (c *Client) GenerateExtractedFacts(ctx context.Context, messages []model.Message, maxTokens int64, operation string, facts *[]model.Fact) error {
	return c.GenerateJSON(ctx, messages, prompts.Messages.System.FactExtraction, maxTokens, operation, extractedFactsResult{facts: facts})
}

func decodeFactJSONResult(schema *provider.StructuredSchema, content string, result any) error {
	decode := func(candidate string) error {
		if extracted, ok := result.(extractedFactsResult); ok {
			return decodeExtractedFacts(schema, candidate, extracted.facts)
		}
		return schema.Decode(candidate, result)
	}
	if flattened := flattenFactGroups(content, schema.Items); flattened != content && decode(flattened) == nil {
		return nil
	}
	err := decode(content)
	if err == nil {
		return nil
	}
	if repaired := repairFactArray(content); repaired != "" && repaired != content && decode(repaired) == nil {
		return nil
	}
	return repairJSONResult(schema, content, decode, err)
}

func decodeExtractedFacts(schema *provider.StructuredSchema, content string, destination *[]model.Fact) error {
	validation, item := *schema, *schema.Items
	item.Required = nil
	item.Properties = maps.Clone(item.Properties)
	// 表示名のnullはmodel.Factで空文字として扱う。
	item.Properties["target_username"] = nil
	validation.Items = &item
	var items []json.RawMessage
	if err := validation.Decode(content, &items); err != nil {
		return err
	}
	facts := make([]model.Fact, 0, len(items))
	emptyMarkers := 0
	for _, raw := range items {
		var fact model.Fact
		if err := json.Unmarshal(raw, &fact); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrInvalidStructuredOutput, err)
		}
		if fact.HasKeyAndValue() {
			facts = append(facts, fact)
		} else if isEmptyFactMarker(raw, fact, item.Properties) {
			emptyMarkers++
		} else {
			facts = append(facts, extractFactCategories(raw, fact, item.Properties)...)
		}
	}
	if len(items) > emptyMarkers && len(facts) == 0 {
		return fmt.Errorf("%w: 有効なファクトがない", provider.ErrInvalidStructuredOutput)
	}
	*destination = facts
	return nil
}

func isEmptyFactMarker(raw json.RawMessage, fact model.Fact, properties map[string]*provider.StructuredSchema) bool {
	if fact.Key != "none" || fact.Value != "" {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["value"]) != `""` {
		return false
	}
	for key := range fields {
		if _, ok := properties[key]; !ok {
			return false
		}
	}
	return true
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
	if extracted, ok := result.(extractedFactsResult); ok {
		result = extracted.facts
	}
	destination, ok := result.(*[]model.Fact)
	if !ok || content == "" {
		return ""
	}
	repaired := repairFactArray(content)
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

func repairFactArray(content string) string {
	content = strings.Trim(content, jsonWhitespace)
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
		rest = repairFactObjectStart(strings.TrimLeft(rest, jsonWhitespace))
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
		rest = strings.TrimLeft(rest[decoder.InputOffset():], jsonWhitespace)
		last := rest == "" || rest == "]" || rest == "}]"
		if repaired.Len() > 1 {
			if last && isFactMetadataOnly(item) {
				break
			}
			repaired.WriteByte(',')
		}
		repaired.Write(item)
		if last {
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

func isFactMetadataOnly(raw json.RawMessage) bool {
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for key := range fields {
		switch key {
		case "target", "target_username", "author", "author_username":
		default:
			return false
		}
	}
	return true
}

func repairFactObjectStart(content string) string {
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
