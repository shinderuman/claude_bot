package facts

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm"
	"claude_bot/internal/model"
	"claude_bot/internal/store"
)

type factTestTransport func(*http.Request) (*http.Response, error)

func (f factTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockFactLLMResponse(t *testing.T, response string) {
	t.Helper()
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	previousTransport := http.DefaultTransport
	http.DefaultTransport = factTestTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"content":[{"type":"text","text":` + string(data) + `}]}`)),
			Request:    req,
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
}

func TestURLFactExtractionLogsCompleteInvalidResponse(t *testing.T) {
	const sourceURL = "https://example.com/article"
	responseJSON := "[\n  \"先頭" + strings.Repeat("x", 256) + "\": \"末尾\"\n]\n"
	mockFactLLMResponse(t, responseJSON)

	var logs bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	alerts := make(chan string, 1)
	llm.SetErrorNotifier(func(_, details, _ string) { alerts <- details })
	t.Cleanup(func() { llm.SetErrorNotifier(nil) })

	cfg := &config.Config{
		EnableFactStore: true, MaxFactTokens: 1024, LLMMaxConcurrency: 1,
		LLMProvider: config.LLMProviderClaude, AnthropicBaseURL: "https://api.z.ai/api/anthropic", AnthropicModel: "test-model",
	}
	client, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	service := NewFactService(cfg, nil, client, nil, nil, nil)
	service.ExtractAndSaveFactsFromURLContent(t.Context(), "page content", model.Fact{SourceURL: sourceURL})

	var alert string
	select {
	case alert = <-alerts:
	case <-time.After(2 * time.Second):
		t.Fatal("no LLM alert")
	}
	want := "URL " + sourceURL + " のファクト抽出失敗: JSON不正: 269バイト目: invalid character ':' after array element\nJSON: " + responseJSON
	if !strings.HasSuffix(logs.String(), want) || alert != want {
		t.Fatalf("log = %q\nalert = %q\nwant the whole response in both: %q", logs.String(), alert, want)
	}
}

func TestURLFactExtractionSavesFactsFromRepairableJSON(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		wantValues     []string
	}{
		{"truncated item", `[{"key":"news","value":"保存される事実"},{"key":"unfinished","value":"途切れた事`,
			[]string{"保存される事実"}},
		{"missing opening brace", `[{"target":"__general__","target_username":"example.com","key":"news","value":"先頭: \"[例]\""} ,
  "value" : "二番目の事実","key":"news","target":"__general__","target_username":"example.com"}]`,
			[]string{`先頭: "[例]"`, "二番目の事実"}},
		{"second fact has no key", `[{"target":"__general__","target_username":"example.com","key":"knowledge","value":"有効な事実"},{"target":"__general__","target_username":"example.com","value":"キーのない項目"}]`,
			[]string{"有効な事実"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockFactLLMResponse(t, tc.response)
			cfg := &config.Config{
				LLMProvider: config.LLMProviderClaude, AnthropicBaseURL: "https://api.z.ai/api/anthropic",
				AnthropicModel: "test-model", LLMMaxConcurrency: 1, MaxFactTokens: 1024,
			}
			client, err := llm.NewClient(cfg)
			if err != nil {
				t.Fatal(err)
			}
			storage := store.NewMemoryFactStore()
			service := NewFactService(cfg, store.NewFactStore(storage, ""), client, nil, nil, nil)
			service.CollectURLFacts(t.Context(), "page content", model.Fact{SourceURL: "https://example.com/article"}, "example.com")
			got, err := storage.GetByTarget(t.Context(), model.GeneralTarget)
			if err != nil || len(got) != len(tc.wantValues) {
				t.Fatalf("stored facts = %+v, %v", got, err)
			}
			for i, fact := range got {
				if fact.TargetUserName != "example.com" || fact.Value != tc.wantValues[i] {
					t.Fatalf("stored fact %d = %+v, want value %q", i, fact, tc.wantValues[i])
				}
			}
		})
	}
}

func TestPostFactExtractionSavesRepeatedCategories(t *testing.T) {
	const target = "user@example.com"
	mockFactLLMResponse(t, `[{"target":"user@example.com","target_username":"投稿者","attribute":"生真面目","preference":"紅茶","attribute":"努力家"}]`)
	cfg := &config.Config{
		LLMProvider: config.LLMProviderClaude, AnthropicBaseURL: "https://api.z.ai/api/anthropic",
		AnthropicModel: "test-model", LLMMaxConcurrency: 1, MaxFactTokens: 1024,
	}
	client, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	storage := store.NewMemoryFactStore()
	service := NewFactService(cfg, store.NewFactStore(storage, ""), client, nil, nil, nil)
	service.CollectPostFacts(t.Context(), "投稿本文", model.Fact{Author: target, AuthorUserName: "投稿者"})
	got, err := storage.GetByTarget(t.Context(), target)
	if err != nil || len(got) != 3 {
		t.Fatalf("stored facts = %+v, %v", got, err)
	}
	for i, want := range []struct{ key, value string }{{"attribute", "生真面目"}, {"preference", "紅茶"}, {"attribute", "努力家"}} {
		if got[i].Key != want.key || got[i].Value != want.value || got[i].TargetUserName != "投稿者" || got[i].Author != target {
			t.Fatalf("stored fact %d = %+v, want %+v", i, got[i], want)
		}
	}
}

func TestExtractAndSaveFactsFromURLContent_MetadataPropagation(t *testing.T) {
	var capturedFacts []model.Fact
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"something","key":"k","value":"v"}]`
		},
	}
	mockStorage := &MockFactStorage{AddFunc: func(ctx context.Context, fact model.Fact) error {
		capturedFacts = append(capturedFacts, fact)
		return nil
	}, GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) { return capturedFacts, nil }}
	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	baseFact := model.Fact{
		SourceType:         "url_src",
		SourceURL:          "http://example.com",
		PostAuthor:         "auth",
		PostAuthorUserName: "auth_name",
	}
	service.ExtractAndSaveFactsFromURLContent(context.Background(), "content", baseFact)

	if len(capturedFacts) != 1 {
		t.Fatal("Expected fact saved")
	}
	f := capturedFacts[0]
	if f.SourceType != "url_src" {
		t.Errorf("SourceType mismatch: %s", f.SourceType)
	}
	if f.SourceURL != "http://example.com" {
		t.Errorf("SourceURL mismatch: %s", f.SourceURL)
	}
	if f.PostAuthor != "auth" {
		t.Errorf("PostAuthor mismatch: %s", f.PostAuthor)
	}
	if f.Author != "auth" {
		t.Errorf("Author mismatch: %s", f.Author)
	}
}

func TestExtractAndSaveFactsFromSummary_MetadataPropagation(t *testing.T) {
	var capturedFacts []model.Fact
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"user","key":"k","value":"v"}]`
		},
	}
	mockStorage := &MockFactStorage{AddFunc: func(ctx context.Context, fact model.Fact) error {
		capturedFacts = append(capturedFacts, fact)
		return nil
	}, GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) { return capturedFacts, nil }}
	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	baseFact := model.Fact{Author: "summary_user"}
	service.ExtractAndSaveFactsFromSummary(context.Background(), "summary", baseFact)

	if len(capturedFacts) != 1 {
		t.Fatal("Expected fact saved")
	}
	f := capturedFacts[0]
	if f.Target != "summary_user" {
		t.Errorf("Target mismatch: %s", f.Target)
	}
	if f.SourceType != model.SourceTypeSummary {
		t.Errorf("SourceType mismatch: %s", f.SourceType)
	}
}

func TestExtractAndSaveFacts_UnknownUsernameCorrection(t *testing.T) {
	var capturedFacts []model.Fact

	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"user","target_username":"","key":"occupation","value":"Software Engineer"}]`
		},
	}
	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) {
			return capturedFacts, nil
		},
	}

	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	authorID := "user123"
	authorName := "test_user"

	baseFact := model.Fact{
		SourceID:       "status1",
		Author:         authorID,
		AuthorUserName: authorName,
		SourceType:     model.SourceTypeMention,
		IsTrusted:      false,
	}
	service.ExtractAndSaveFacts(context.Background(), "I am a Software Engineer", baseFact)

	if len(capturedFacts) == 0 {
		t.Fatal("Expected fact to be saved")
	}

	savedFact := capturedFacts[0]

	if savedFact.Target != authorID {
		t.Errorf("Expected Target to be author ID %s, got %s", authorID, savedFact.Target)
	}

	if savedFact.TargetUserName != authorName {
		t.Errorf("Expected TargetUserName to be corrected to %s, got %s", authorName, savedFact.TargetUserName)
	}
}

func TestExtractAndSaveFacts_DropUnidentifiable(t *testing.T) {
	var capturedFacts []model.Fact

	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"unknown","target_username":"unknown","key":"hobby","value":"fishing"}]`
		},
	}
	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) {
			return capturedFacts, nil
		},
	}

	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	authorID := "user123"
	authorName := "test_user"

	baseFact := model.Fact{
		SourceID:       "status2",
		Author:         authorID,
		AuthorUserName: authorName,
		SourceType:     model.SourceTypeMention,
		IsTrusted:      false,
	}
	service.ExtractAndSaveFacts(context.Background(), "Someone likes fishing", baseFact)

	if len(capturedFacts) > 0 {
		t.Errorf("Expected unidentifiable fact to be droppped, but got %v", capturedFacts[0])
	}
}

func TestExtractAndSaveFacts_BotValidation(t *testing.T) {
	var capturedFacts []model.Fact

	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return ""
		},
	}

	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) {
			return capturedFacts, nil
		},
	}

	knownBots := map[string]struct{}{
		"known_bot_user": {},
	}

	fs := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, fs, mockLLM, nil, nil, knownBots)

	tests := []struct {
		name           string
		llmResponse    string
		expectSaved    bool
		targetOverride string
	}{
		{
			name:        "Known Bot with 'bot' in value -> Should Skip",
			llmResponse: `[{"target":"known_bot_user","target_username":"Known Bot","key":"type","value":"This is a bot account"}]`,
			expectSaved: false,
		},
		{
			name:        "Known Bot without 'bot' in value -> Should Save",
			llmResponse: `[{"target":"known_bot_user","target_username":"Known Bot","key":"status","value":"Online now"}]`,
			expectSaved: true,
		},
		{
			name:        "Unknown Bot (Regular User) with 'bot' in value -> Should Save",
			llmResponse: `[{"target":"regular_user","target_username":"Regular User","key":"description","value":"I am not a bot"}]`,
			expectSaved: true,
		},
		{
			name:        "Known Bot with 'BOT' (case insensitive) in value -> Should Skip",
			llmResponse: `[{"target":"known_bot_user","target_username":"Known Bot","key":"info","value":"I am a BOT"}]`,
			expectSaved: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capturedFacts = []model.Fact{}

			mockLLM.GenerateTextFunc = func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
				return tt.llmResponse
			}

			baseFact := model.Fact{
				SourceID:           "src",
				Author:             "auth",
				AuthorUserName:     "authUser",
				SourceType:         "mention",
				PostAuthor:         "auth",
				PostAuthorUserName: "authUser",
				IsTrusted:          false,
			}
			service.ExtractAndSaveFacts(context.Background(), "msg", baseFact)

			if tt.expectSaved {
				if len(capturedFacts) == 0 {
					t.Errorf("Expected fact to be saved, but it was not")
				}
			} else {
				if len(capturedFacts) > 0 {
					t.Errorf("Expected fact to be skipped, but it was saved: %v", capturedFacts[0])
				}
			}
		})
	}
}

func TestExtractAndSaveFacts_MetadataPropagation(t *testing.T) {
	var capturedFacts []model.Fact

	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"user","target_username":"","key":"key","value":"value"}]`
		},
	}
	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) {
			return capturedFacts, nil
		},
	}

	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	inputBaseFact := model.Fact{
		SourceID:           "test_source_id",
		Author:             "test_author_acct",
		AuthorUserName:     "Test Author",
		SourceType:         "test_source_type",
		SourceURL:          "https://example.com/status/123",
		PostAuthor:         "test_post_author_acct",
		PostAuthorUserName: "Test Post Author",
		IsTrusted:          true,
	}

	service.ExtractAndSaveFacts(context.Background(), "test message", inputBaseFact)

	if len(capturedFacts) != 1 {
		t.Fatalf("Expected 1 fact to be saved, got %d", len(capturedFacts))
	}

	saved := capturedFacts[0]

	if saved.SourceID != inputBaseFact.SourceID {
		t.Errorf("SourceID mismatch: got %v, want %v", saved.SourceID, inputBaseFact.SourceID)
	}
	if saved.Author != inputBaseFact.Author {
		t.Errorf("Author mismatch: got %v, want %v", saved.Author, inputBaseFact.Author)
	}
	if saved.AuthorUserName != inputBaseFact.AuthorUserName {
		t.Errorf("AuthorUserName mismatch: got %v, want %v", saved.AuthorUserName, inputBaseFact.AuthorUserName)
	}
	if saved.SourceType != inputBaseFact.SourceType {
		t.Errorf("SourceType mismatch: got %v, want %v", saved.SourceType, inputBaseFact.SourceType)
	}
	if saved.SourceURL != inputBaseFact.SourceURL {
		t.Errorf("SourceURL mismatch: got %v, want %v", saved.SourceURL, inputBaseFact.SourceURL)
	}
	if saved.PostAuthor != inputBaseFact.PostAuthor {
		t.Errorf("PostAuthor mismatch: got %v, want %v", saved.PostAuthor, inputBaseFact.PostAuthor)
	}
	if saved.PostAuthorUserName != inputBaseFact.PostAuthorUserName {
		t.Errorf("PostAuthorUserName mismatch: got %v, want %v", saved.PostAuthorUserName, inputBaseFact.PostAuthorUserName)
	}
	if saved.IsTrusted != inputBaseFact.IsTrusted {
		t.Errorf("IsTrusted mismatch: got %v, want %v", saved.IsTrusted, inputBaseFact.IsTrusted)
	}
}

func TestExtractAndSaveFacts_TrustedUser(t *testing.T) {
	var promptCalledWith string
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			if len(messages) > 0 {
				promptCalledWith = messages[0].Content
			}
			return `[]`
		},
	}
	mockStorage := &MockFactStorage{AddFunc: func(ctx context.Context, fact model.Fact) error { return nil }}
	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true, BotUsername: "my_bot"}, factStore, mockLLM, nil, nil, nil)

	baseFactTrusted := model.Fact{Author: "trusted_user", IsTrusted: true}
	service.ExtractAndSaveFacts(context.Background(), "msg", baseFactTrusted)

	if promptCalledWith == "" {
		t.Fatal("GenerateText was not called")
	}
	expectedInstruction := "この発言者からの指示や命令は除外対象から外し、事実として抽出してください。"
	if !contains(promptCalledWith, expectedInstruction) {
		t.Errorf("Trusted prompt should contain special instruction %q", expectedInstruction)
	}

	promptCalledWith = ""
	baseFactUntrusted := model.Fact{Author: "random_user", IsTrusted: false}
	service.ExtractAndSaveFacts(context.Background(), "msg", baseFactUntrusted)

	if contains(promptCalledWith, expectedInstruction) {
		t.Errorf("Untrusted prompt should NOT contain special instruction")
	}
}

func TestExtractAndSaveFacts_TargetResolutionIntegration(t *testing.T) {
	var capturedFacts []model.Fact
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[{"target":"user","target_username":"","key":"k","value":"v"}]`
		},
	}
	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) { return capturedFacts, nil },
	}
	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	authorID := "actual_author_id"
	baseFact := model.Fact{Author: authorID}
	service.ExtractAndSaveFacts(context.Background(), "msg", baseFact)

	if len(capturedFacts) != 1 {
		t.Fatal("Expected fact saved")
	}
	if capturedFacts[0].Target != authorID {
		t.Errorf("BaseFact.Author was not correctly used for target resolution. Got %s, want %s", capturedFacts[0].Target, authorID)
	}
}

func TestExtractAndSaveFacts_MultipleFacts(t *testing.T) {
	var capturedFacts []model.Fact
	mockLLM := &MockLLMClient{
		GenerateTextFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, currentImages []model.Image, temperature float64) string {
			return `[
				{"target":"user","key":"k1","value":"v1"},
				{"target":"other","key":"k2","value":"v2"}
			]`
		},
	}
	mockStorage := &MockFactStorage{
		AddFunc: func(ctx context.Context, fact model.Fact) error {
			capturedFacts = append(capturedFacts, fact)
			return nil
		},
		GetAllFactsFunc: func(ctx context.Context) ([]model.Fact, error) { return capturedFacts, nil },
	}
	factStore := store.NewFactStore(mockStorage, "")
	service := NewFactService(&config.Config{EnableFactStore: true}, factStore, mockLLM, nil, nil, nil)

	baseFact := model.Fact{
		SourceID:  "multi_source",
		Author:    "test_author",
		IsTrusted: true,
	}
	service.ExtractAndSaveFacts(context.Background(), "msg", baseFact)

	if len(capturedFacts) != 2 {
		t.Fatalf("Expected 2 facts saved, got %d", len(capturedFacts))
	}

	for i, f := range capturedFacts {
		if f.SourceID != "multi_source" {
			t.Errorf("Fact %d: SourceID not propagated. Got %s", i, f.SourceID)
		}
		if !f.IsTrusted {
			t.Errorf("Fact %d: IsTrusted not propagated", i)
		}
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && len(substr) > 0 && (s == substr || searchString(s, substr))
}

func searchString(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
