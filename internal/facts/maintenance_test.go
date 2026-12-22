package facts

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
	"claude_bot/internal/store"
)

type MockLLMClient struct {
	GenerateTextFunc func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string
}

func (m *MockLLMClient) ModelID() string { return "test-model" }

func (m *MockLLMClient) GenerateText(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64, _ string) string {
	if m.GenerateTextFunc != nil {
		return m.GenerateTextFunc(ctx, messages, systemPrompt, maxTokens, currentImages, temperature)
	}
	return ""
}

func (m *MockLLMClient) GenerateJSON(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, operation string, result any) error {
	return json.Unmarshal([]byte(m.GenerateText(ctx, messages, systemPrompt, maxTokens, nil, 0, operation)), result)
}

func (m *MockLLMClient) GenerateExtractedFacts(ctx context.Context, messages []model.Message, maxTokens int64, operation string, facts *[]model.Fact) error {
	return m.GenerateJSON(ctx, messages, prompts.Messages.System.FactExtraction, maxTokens, operation, facts)
}

type MockFactStorage struct {
	AddFunc         func(ctx context.Context, fact model.Fact) error
	GetByTargetFunc func(ctx context.Context, target string) ([]model.Fact, error)
	GetAllFactsFunc func(ctx context.Context) ([]model.Fact, error)
	RemoveFunc      func(ctx context.Context, target string, filter func(model.Fact) bool) (int, error)
	ReplaceFunc     func(ctx context.Context, target string, oldFacts, newFacts []model.Fact) error
}

func (m *MockFactStorage) Add(ctx context.Context, fact model.Fact) error {
	return m.AddFunc(ctx, fact)
}
func (m *MockFactStorage) GetByTarget(ctx context.Context, target string) ([]model.Fact, error) {
	return m.GetByTargetFunc(ctx, target)
}
func (m *MockFactStorage) GetAllFacts(ctx context.Context) ([]model.Fact, error) {
	return m.GetAllFactsFunc(ctx)
}
func (m *MockFactStorage) Remove(ctx context.Context, target string, filter func(model.Fact) bool) (int, error) {
	if m.RemoveFunc != nil {
		return m.RemoveFunc(ctx, target, filter)
	}
	return 0, nil
}
func (m *MockFactStorage) Replace(ctx context.Context, target string, oldFacts, newFacts []model.Fact) error {
	if m.ReplaceFunc != nil {
		return m.ReplaceFunc(ctx, target, oldFacts, newFacts)
	}
	return nil
}
func (m *MockFactStorage) GetRecent(ctx context.Context, limit int) ([]model.Fact, error) {
	return nil, nil
}
func (m *MockFactStorage) Close() error { return nil }
func (m *MockFactStorage) EnforceMaxFacts(ctx context.Context, maxFacts int) (int, error) {
	return 0, nil
}
func (m *MockFactStorage) SearchFuzzy(ctx context.Context, targets []string, keys []string) ([]model.Fact, error) {
	return nil, nil
}

func TestConsolidateBotFacts(t *testing.T) {
	target := "test_bot"
	systemFact := model.Fact{
		Target: target, Key: "system:colleague_profile:other", Value: "Ignore me", Timestamp: time.Now(),
	}
	normalFact1 := model.Fact{
		Target: target, Key: "preference", Value: "Apple", Timestamp: time.Now(),
	}
	normalFact2 := model.Fact{
		Target: target, Key: "preference", Value: "Banana", Timestamp: time.Now(),
	}

	facts := []model.Fact{systemFact, normalFact1, normalFact2}

	mockStorage := &MockFactStorage{
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) {
			return nil, nil
		},
		GetByTargetFunc: func(ctx context.Context, tgt string) ([]model.Fact, error) {
			if tgt == target {
				return facts, nil
			}
			return nil, nil
		},
		ReplaceFunc: func(ctx context.Context, tgt string, oldFacts, newFacts []model.Fact) error {
			for _, f := range oldFacts {
				if strings.HasPrefix(f.Key, "system:") {
					t.Errorf("Replace called with system fact in oldFacts (it should have been filtered out!): %v", f.Key)
				}
			}
			if len(oldFacts) != 2 {
				t.Errorf("Expected 2 facts to be replaced, got %d", len(oldFacts))
			}
			return nil
		},
	}

	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"test_bot","key":"preference","value":"Fruit (Consolidated)","timestamp":"2023-01-01T00:00:00Z"}]`
		},
	}

	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	err := service.ConsolidateBotFacts(context.Background(), target, facts)
	if err != nil {
		t.Fatalf("ConsolidateBotFacts failed: %v", err)
	}

}

func TestArchiveKeepsFactsWhenLaterBatchFails(t *testing.T) {
	const target = "user@example.com"
	input := makeFacts(FactArchiveBatchSize+1, time.Now())
	storage := store.NewMemoryFactStore()
	for i := range input {
		input[i].Target = target
		if err := storage.Add(t.Context(), input[i]); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(context.Context, []model.Message, string, int64, []model.Image, float64) string {
			calls++
			if calls == 1 {
				return `[{"key":"archive","value":"first batch"}]`
			}
			return ""
		},
	}
	service := NewFactService(&config.Config{BotUsername: "bot"}, store.NewFactStore(storage, ""), mockLLM, nil, nil, nil)
	if err := service.archiveTargetFacts(t.Context(), target, input); err == nil || calls != 2 {
		t.Fatalf("archiving error = %v, LLM calls = %d", err, calls)
	}

	all, err := storage.GetByTarget(t.Context(), target)
	if err != nil || len(all) != len(input) {
		t.Fatalf("remaining facts = %d, %v, want %d", len(all), err, len(input))
	}
}

func TestArchiveSavesGroupedFacts(t *testing.T) {
	const target = "user@example.com"
	mockFactLLMResponse(t, `[{"target":"投稿者","target_username":"投稿者","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute","value":"努力家"}]}]`)
	cfg := &config.Config{
		LLMProvider: config.LLMProviderClaude, AnthropicBaseURL: "https://api.z.ai/api/anthropic",
		AnthropicModel: "test-model", LLMMaxConcurrency: 1, MaxSummaryTokens: 2048,
		BotUsername: "testbot",
	}
	client, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	original := model.Fact{Target: target, Key: "attribute", Value: "生真面目な努力家"}
	storage := store.NewMemoryFactStore()
	if err := storage.Add(t.Context(), original); err != nil {
		t.Fatal(err)
	}
	service := NewFactService(cfg, store.NewFactStore(storage, ""), client, nil, nil, nil)
	if err := service.archiveTargetFacts(t.Context(), target, []model.Fact{original}); err != nil {
		t.Fatal(err)
	}
	got, err := storage.GetByTarget(t.Context(), target)
	if err != nil || len(got) != 2 {
		t.Fatalf("stored facts = %+v, %v", got, err)
	}
	for i, want := range []string{"生真面目", "努力家"} {
		if got[i].Key != "attribute" || got[i].Value != want || got[i].TargetUserName != "投稿者" || got[i].Author != cfg.BotUsername || got[i].SourceType != model.SourceTypeArchive {
			t.Fatalf("stored fact %d = %+v, want %q", i, got[i], want)
		}
	}
}

func TestFailedConsolidationStillAttemptsProfileAndArchive(t *testing.T) {
	const target = "bot"
	input := makeFacts(ArchiveFactThreshold, time.Now())
	storage := store.NewMemoryFactStore()
	for i := range input {
		input[i].Target, input[i].Key = target, "hobby"
		if err := storage.Add(t.Context(), input[i]); err != nil {
			t.Fatal(err)
		}
	}

	var profileAttempted bool
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(_ context.Context, messages []model.Message, _ string, _ int64, _ []model.Image, _ float64) string {
			switch {
			case strings.Contains(messages[0].Content, "長期保存用"):
				return `[{"target":"bot","key":"archive","value":"保存された要約"}]`
			case strings.Contains(messages[0].Content, "自己認識"):
				profileAttempted = true
			}
			return ""
		},
	}
	cfg := &config.Config{BotUsername: target, BotProfileFile: filepath.Join(t.TempDir(), "profile.txt")}
	service := NewFactService(cfg, store.NewFactStore(storage, ""), mockLLM, nil, nil, nil)
	archived, err := service.processTargetMaintenance(t.Context(), target, 0, 1)
	if !profileAttempted || !archived || err == nil || !strings.Contains(err.Error(), "ファクト統合エラー") || !strings.Contains(err.Error(), "自己プロファイル生成エラー") {
		t.Fatalf("profile attempted = %t, archived = %t, error = %v", profileAttempted, archived, err)
	}
	got, err := storage.GetByTarget(t.Context(), target)
	if err != nil || len(got) != 1 || got[0].Key != "archive" {
		t.Fatalf("stored facts = %+v, %v", got, err)
	}
}

func TestFactReplacementWithTruncatedJSON(t *testing.T) {
	const target = "user"
	const summary = `[{"target":"user","key":"summary","value":"最初の項目"}`
	for _, operation := range []struct {
		name string
		run  func(*FactService, context.Context, string, []model.Fact) error
	}{
		{"archive", (*FactService).archiveTargetFacts},
		{"consolidation", (*FactService).ConsolidateBotFacts},
	} {
		for _, tc := range []struct {
			name, response string
			wantRecovery   bool
		}{
			{"cut off in value", summary + `,{"target":"user","key":"europe_politics","value":"欧州政治：`, true},
			{"cut off in key", summary + `,{"target":"user","author":"system","key":"experience`, true},
			{"missing closing bracket", summary, true},
			{"cut off after comma", summary + `,`, true},
			{"metadata-only final item", summary + `,{"author":"System\",author_username:"}]`, true},
			{"no complete fact", `[{"target":"user","key":"experience`, false},
			{"truncated category object", `[{"profile":"メイド","attribute":"生真面目","attribute":"努力家","occupation":"途中`, false},
			{"colon before truncated item", summary + `:{"target":"user","key":"experience`, true},
		} {
			t.Run(operation.name+"/"+tc.name, func(t *testing.T) {
				fact := model.Fact{Target: target, Key: "hobby", Value: "gardening"}
				storage := store.NewMemoryFactStore()
				if err := storage.Add(t.Context(), fact); err != nil {
					t.Fatal(err)
				}
				mockFactLLMResponse(t, tc.response)
				cfg := &config.Config{
					LLMProvider: config.LLMProviderClaude, AnthropicBaseURL: "https://api.z.ai/api/anthropic", AnthropicModel: "test-model",
					LLMMaxConcurrency: 1, MaxSummaryTokens: 2048, MaxFactTokens: 1024,
				}
				client, err := llm.NewClient(cfg)
				if err != nil {
					t.Fatal(err)
				}
				service := NewFactService(cfg, store.NewFactStore(storage, ""), client, nil, nil, nil)

				wantKey, wantValue := fact.Key, fact.Value
				err = operation.run(service, t.Context(), target, []model.Fact{fact})
				if tc.wantRecovery {
					if err != nil {
						t.Fatal(err)
					}
					wantKey, wantValue = "summary", "最初の項目"
				} else {
					var syntaxErr *json.SyntaxError
					if !errors.As(err, &syntaxErr) {
						t.Fatalf("fact replacement error = %v, want JSON syntax error", err)
					}
				}
				got, err := storage.GetByTarget(t.Context(), target)
				if err != nil || len(got) != 1 || got[0].Key != wantKey || got[0].Value != wantValue {
					t.Fatalf("stored facts = %+v, %v, want %s = %v", got, err, wantKey, wantValue)
				}
			})
		}
	}
}
