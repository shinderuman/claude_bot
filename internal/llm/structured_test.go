package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"claude_bot/internal/config"
	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

func (m *MockProvider) SupportsStructuredOutput() bool { return true }

func (m *MockProvider) GenerateStructuredContent(ctx context.Context, modelID string, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64, schema *provider.StructuredSchema) (string, string, error) {
	return m.GenerateContent(ctx, modelID, messages, systemPrompt, maxTokens, images, temperature)
}

type structuredProviderMock struct {
	textOnly        bool
	mu              sync.Mutex
	structuredCalls int
	contentCalls    int
	structured      string
	structuredErr   error
	content         string
}

func (m *structuredProviderMock) SupportsStructuredOutput() bool { return !m.textOnly }

func (m *structuredProviderMock) GenerateContent(context.Context, string, []model.Message, string, int64, []model.Image, float64) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contentCalls++
	return m.content, "{}", nil
}

func (m *structuredProviderMock) GenerateStructuredContent(context.Context, string, []model.Message, string, int64, []model.Image, float64, *provider.StructuredSchema) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.structuredCalls++
	return m.structured, "{}", m.structuredErr
}

func (m *structuredProviderMock) IsRetryable(error) bool   { return false }
func (m *structuredProviderMock) IsBadRequest(error) bool  { return false }
func (m *structuredProviderMock) IsRateLimited(error) bool { return false }

func structuredTestClient(p provider.Provider) *Client {
	return &Client{
		provider: p,
		config: &config.Config{
			LLMMaxConcurrency: 1,
			LLMMaxRetries:     0,
		},
		semaphore: make(chan struct{}, 1),
	}
}

func generateJSONForTest(ctx context.Context, client *Client, prompt string) string {
	var result json.RawMessage
	if err := client.GenerateJSON(ctx, []model.Message{{Role: model.RoleUser, Content: "query"}}, prompt, 100, "テスト生成", &result); err != nil {
		return ""
	}
	return string(result)
}

func TestGenerateJSONUsesStructuredOutputWithoutFallback(t *testing.T) {
	p := &structuredProviderMock{
		structured: `{"target_candidates":[],"keys":[]}`,
		content:    "text result",
	}
	client := structuredTestClient(p)

	got := generateJSONForTest(context.Background(), client, prompts.Messages.System.FactQuery)
	if got != p.structured {
		t.Fatalf("GenerateJSON() = %q, want %q", got, p.structured)
	}
	if p.structuredCalls != 1 || p.contentCalls != 0 {
		t.Fatalf("calls = structured:%d content:%d, want 1/0", p.structuredCalls, p.contentCalls)
	}
}

func TestGenerateJSONRetriesOnlyMalformedFunctionCallsAsText(t *testing.T) {
	for _, test := range []struct {
		name     string
		result   string
		err      error
		wantText bool
	}{
		{name: "missing result", err: provider.ErrInvalidStructuredOutput},
		{name: "schema mismatch", result: `{"target_candidates":[]}`},
		{name: "malformed function call", err: provider.ErrMalformedFunctionCall, wantText: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &structuredProviderMock{
				structured: test.result, structuredErr: test.err,
				content: `{"target_candidates":[],"keys":[]}`,
			}
			client := structuredTestClient(p)
			got := generateJSONForTest(t.Context(), client, prompts.Messages.System.FactQuery)
			wantResult, wantTextCalls := "", 0
			if test.wantText {
				wantResult, wantTextCalls = p.content, 1
			}
			if got != wantResult || p.structuredCalls != 1 || p.contentCalls != wantTextCalls {
				t.Fatalf("result = %q, requests = %d structured and %d text", got, p.structuredCalls, p.contentCalls)
			}
		})
	}
}

func TestGenerateJSONRecoversFactsWhenOrdinaryResponseIsIncomplete(t *testing.T) {
	const diagnostic = `[{"key":"complete","value":"保つ本文"},{"key":"cut","value":"途中`
	const incomplete = "```json\n" + `[{"key":"cut","value":"最後まで生成されなかった`
	for _, tc := range []struct {
		name, diagnostic, normal, wantKey string
	}{
		{"use complete diagnostic fact", diagnostic, incomplete, "complete"},
		{"prefer valid ordinary response", diagnostic, `[{"key":"normal","value":"通常生成"}]`, "normal"},
		{"ignore empty diagnostic fact", `[{"key":" ","value":"empty"},{"key":"cut`, incomplete, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{
				structured: tc.diagnostic, content: tc.normal, structuredErr: provider.ErrMalformedFunctionCall,
			}
			var facts []model.Fact
			err := structuredTestClient(p).GenerateJSON(t.Context(), nil, prompts.Messages.System.FactExtraction, 100, "ファクトアーカイブ", &facts)
			if p.structuredCalls != 1 || p.contentCalls != 1 {
				t.Fatalf("requests = %d structured, %d text", p.structuredCalls, p.contentCalls)
			}
			if tc.wantKey == "" {
				if err == nil || !strings.HasSuffix(err.Error(), "\nJSON: "+tc.normal) || len(facts) != 0 {
					t.Fatalf("facts = %+v, error = %v", facts, err)
				}
				return
			}
			if err != nil || len(facts) != 1 || facts[0].Key != tc.wantKey {
				t.Fatalf("facts = %+v, error = %v, want %q", facts, err, tc.wantKey)
			}
			if tc.wantKey == "complete" && facts[0].Value != "保つ本文" {
				t.Fatalf("restored value = %q", facts[0].Value)
			}
		})
	}
}

func TestTextOnlyProviderSendsOneRequestAndValidatesJSON(t *testing.T) {
	for _, test := range []struct {
		result     string
		wantErr    string
		wantResult string
	}{
		{result: `{"target_candidates":[],"keys":[]}`},
		{result: `{"target_candidates":[],"keys":"user"}`, wantResult: `{"keys":["user"],"target_candidates":[]}`},
		{result: `{"target_candidates":"user","keys":["hobby"]}`, wantResult: `{"keys":["hobby"],"target_candidates":["user"]}`},
		{result: `{"target_candidates":[],"keys":[1]}`, wantErr: "keys: [0]: 文字列が必要"},
		{result: `{"keys":["hobby"]}`},
		{result: `{"keys":[`, wantErr: "9バイト目: unexpected end"},
		{result: "```json\n" + `{"keys":[]}` + "\n```", wantResult: `{"keys":[]}`},
	} {
		p := &structuredProviderMock{textOnly: true, content: test.result}
		client := structuredTestClient(p)
		var result json.RawMessage
		err := client.GenerateJSON(t.Context(), nil, prompts.Messages.System.FactQuery, 100, "検索クエリ生成", &result)
		if test.wantErr == "" {
			want := test.wantResult
			if want == "" {
				want = test.result
			}
			if err != nil || string(result) != want {
				t.Errorf("result = %q, %v, want %q", result, err, want)
			}
		} else if !errors.Is(err, provider.ErrInvalidStructuredOutput) || !strings.Contains(err.Error(), test.wantErr) || len(result) != 0 {
			t.Errorf("result = %q, %v, want %q", result, err, test.wantErr)
		} else if !strings.HasSuffix(err.Error(), "\nJSON: "+test.result) {
			t.Errorf("error = %q, want the whole response %q", err, test.result)
		}
		if p.structuredCalls != 0 || p.contentCalls != 1 {
			t.Errorf("calls = %d structured and %d text, want 0 and 1", p.structuredCalls, p.contentCalls)
		}
	}
}

func TestGenerateJSONRecoversPreviousResponseForms(t *testing.T) {
	for _, tc := range []struct {
		name, prompt, input, want string
	}{
		{"premature array closer", prompts.Messages.System.FactExtraction,
			`[{"target":"first","key":"k","value":"v"},{"target":"second","key":"k","value":"v"],"target":"third","key":"k","value":"v"}]`,
			`[{"target":"first","key":"k","value":"v"},{"target":"second","key":"k","value":"v"}]`},
		{"repeated extra object markers and truncated final item", prompts.Messages.System.FactExtraction,
			`[{"target":"x","key":"first","value":"本文: \"{\"target\""},"{"target":"x","key":"second","value":"2"},{"{"target":"x","key":"third","value":"3"},{"{"target":"x","key":"fourth","value":"4"},{"{"target":"x","key":"unfinished","value":"途中`,
			`[{"target":"x","key":"first","value":"本文: \"{\"target\""},{"target":"x","key":"second","value":"2"},{"target":"x","key":"third","value":"3"},{"target":"x","key":"fourth","value":"4"}]`},
		{"full-width colon and extra commas", prompts.Messages.System.FactExtraction,
			`[{"key":"first","value"："値：本文"},,{"key":"second","value":"v"},]`,
			`[{"key":"first","value":"値：本文"},{"key":"second","value":"v"}]`},
		{"missing closing search object brace", prompts.Messages.System.FactQuery,
			`{"target_candidates":["author"],"keys":["topic"]`, `{"target_candidates":["author"],"keys":["topic"]}`},
		{"minimal chat intent", prompts.Messages.System.IntentClassification, `{"intent":"chat"}`, `{"intent":"chat"}`},
		{"SVG JSON with surrounding text", prompts.Messages.System.ImageGeneration,
			`Result: {"svg":"<svg/>"} Done.`, `{"svg":"<svg/>"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := structuredTestClient(&structuredProviderMock{textOnly: true, content: tc.input})
			var result json.RawMessage
			if err := client.GenerateJSON(t.Context(), nil, tc.prompt, 100, "テスト生成", &result); err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := json.Compact(&got, result); err != nil || got.String() != tc.want {
				t.Fatalf("result = %q, %v, want %q", result, err, tc.want)
			}
		})
	}
}

func TestGenerateExtractedFactsRepairsLoggedResponses(t *testing.T) {
	first := model.Fact{Target: "__general__", TargetUserName: "example.com", Key: "knowledge", Value: "本文，句読点"}
	second := model.Fact{Target: "__general__", TargetUserName: "example.com", Key: "news", Value: "二番目の事実"}
	const firstJSON = `{"target":"__general__","target_username":"example.com","key":"knowledge","value":"本文，句読点"}`
	const secondJSON = `{"target":"__general__","target_username":"example.com","key":"news","value":"二番目の事実"}`
	for _, tc := range []struct {
		name, input string
		want        []model.Fact
	}{
		{"full-width separator", "[" + firstJSON + "，" + secondJSON + "]", []model.Fact{first, second}},
		{"missing key quote", "[" + firstJSON + "," + strings.Replace(secondJSON, `"target"`, `target"`, 1) + "]", []model.Fact{first, second}},
		{"extra opening quote and closing brace", "[" + firstJSON + ",\"" + secondJSON + ",{}}]", []model.Fact{first, second}},
		{"category used as property", `[{"target":"mesugakiroid","target_username":"暁月ギガナ","attribute":"健康優良児"}]`,
			[]model.Fact{{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "健康優良児"}}},
		{"multiple and repeated categories", `[{"target":"mesugakiroid","target_username":"暁月ギガナ","attribute":"健康優良児","preference":"紅茶","attribute":"負けず嫌い"}]`,
			[]model.Fact{
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "健康優良児"},
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "preference", Value: "紅茶"},
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "負けず嫌い"},
			}},
		{"unknown category", `[{"target":"mesugakiroid","unknown":"健康優良児"}]`, nil},
		{"unrelated fields with a category", `[{"date":"2023-07-15","location":"Tokyo","description":"New tech conference announced"}]`, nil},
		{"nonstring category", `[{"target":"mesugakiroid","attribute":["健康優良児"]}]`, nil},
		{"incomplete key and value", `[{"target":"mesugakiroid","key":"other","attribute":"健康優良児"}]`, nil},
		{"valid key and value", `[{"target":"__general__","target_username":"example.com","key":"knowledge","value":"本文，句読点","attribute":"無関係"}]`, []model.Fact{first}},
		{"empty response", "", nil},
		{"incomplete array", "[", nil},
		{"unrelated object", `{"events":[{"date":"2023-07-15","location":"Tokyo","description":"New tech conference announced"}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{textOnly: true, content: tc.input}
			var got []model.Fact
			err := structuredTestClient(p).GenerateExtractedFacts(t.Context(), nil, 1024, "ファクト抽出", &got)
			if tc.want == nil {
				if !errors.Is(err, provider.ErrInvalidStructuredOutput) || len(got) != 0 {
					t.Fatalf("facts = %+v, error = %v, want invalid structured output", got, err)
				}
			} else if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("facts = %+v, error = %v, want %+v", got, err, tc.want)
			}
			if p.contentCalls != 1 || p.structuredCalls != 0 {
				t.Fatalf("requests = %d text, %d structured", p.contentCalls, p.structuredCalls)
			}
		})
	}
}

func TestGenerateJSONRepairsGroupedFacts(t *testing.T) {
	first := model.Fact{Target: "testbot", TargetUserName: "メイド", Key: "attribute", Value: "生真面目"}
	second := model.Fact{Target: "testbot", TargetUserName: "メイド", Key: "attribute", Value: "努力家"}
	ordinary := model.Fact{Target: "other", Key: "preference", Value: "紅茶"}
	const group = `{"target":"testbot","target_username":"メイド","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute","value":"努力家"}]}`
	for _, tc := range []struct {
		name, input string
		want        []model.Fact
	}{
		{"grouped facts", "[" + group + "]", []model.Fact{first, second}},
		{"mixed records", `[{"target":"other","key":"preference","value":"紅茶"},` + group + "]", []model.Fact{ordinary, first, second}},
		{"incomplete child", `[{"target":"testbot","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute"}]}]`, nil},
		{"conflicting target", `[{"target":"testbot","facts":[{"target":"other","key":"attribute","value":"生真面目"}]}]`, nil},
		{"truncated group", `[{"target":"testbot","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute","value":"途中`, nil},
		{"truncated consolidation", `[{"profile":"メイド","attribute":"生真面目","attribute":"努力家","occupation":"途中`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{textOnly: true, content: tc.input}
			var got []model.Fact
			err := structuredTestClient(p).GenerateJSON(t.Context(), nil, prompts.Messages.System.FactExtraction, 2048, "ファクトアーカイブ", &got)
			if tc.want == nil {
				if !errors.Is(err, provider.ErrInvalidStructuredOutput) || len(got) != 0 {
					t.Fatalf("facts = %+v, error = %v, want invalid structured output", got, err)
				}
			} else if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("facts = %+v, error = %v, want %+v", got, err, tc.want)
			}
			if p.contentCalls != 1 || p.structuredCalls != 0 {
				t.Fatalf("requests = %d text, %d structured", p.contentCalls, p.structuredCalls)
			}
		})
	}
}

func TestGenerateJSONKeepsUsingSupportedTools(t *testing.T) {
	p := &structuredProviderMock{structured: `{"target_candidates":[],"keys":[]}`}
	client := structuredTestClient(p)

	for i := 0; i < 3; i++ {
		got := generateJSONForTest(context.Background(), client, prompts.Messages.System.FactQuery)
		if got != p.structured {
			t.Fatalf("GenerateJSON() = %q, want %q", got, p.structured)
		}
	}
	if p.structuredCalls != 3 || p.contentCalls != 0 {
		t.Fatalf("calls = structured:%d content:%d, want 3/0", p.structuredCalls, p.contentCalls)
	}
}

func TestGenerateJSONKeepsUsingToolsAfterInvalidResult(t *testing.T) {
	p := &structuredProviderMock{
		structured: `{"target_candidates":[],"keys":[]}`,
		content:    "text result",
	}
	client := structuredTestClient(p)
	got := generateJSONForTest(context.Background(), client, prompts.Messages.System.FactQuery)
	if got != p.structured {
		t.Fatalf("first GenerateJSON() = %q, want %q", got, p.structured)
	}

	p.structuredErr = provider.ErrInvalidStructuredOutput
	for _, prompt := range []string{prompts.Messages.System.IntentClassification, prompts.Messages.System.FactQuery, prompts.Messages.System.FactExtraction} {
		got := generateJSONForTest(context.Background(), client, prompt)
		if got != "" {
			t.Fatalf("GenerateJSON() = %q after an invalid result", got)
		}
	}
	if p.structuredCalls != 4 || p.contentCalls != 0 {
		t.Fatalf("calls = structured:%d content:%d, want 4/0", p.structuredCalls, p.contentCalls)
	}
}

func TestGenerateJSONRejectsTextInToolResponse(t *testing.T) {
	var toolRequests, textRequests atomic.Int32
	result := `{"target_candidates":[],"keys":[]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		content := map[string]any{"type": "text", "text": result}
		if len(request.Tools) > 0 {
			if toolRequests.Add(1) == 1 {
				content = map[string]any{
					"type": "tool_use", "id": "tool_test", "name": "submit_json_result",
					"input": map[string]any{"result": json.RawMessage(result)},
				}
			}
		} else {
			textRequests.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": "test-model",
			"content": []any{content}, "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
		}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()

	client, err := NewClient(&config.Config{
		LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1,
		AnthropicBaseURL: server.URL, AnthropicAuthToken: "test-token", AnthropicModel: "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		var got json.RawMessage
		err := client.GenerateJSON(t.Context(), []model.Message{{Role: model.RoleUser, Content: "query"}},
			prompts.Messages.System.FactQuery, 100, "検索クエリ生成", &got)
		if i == 0 {
			if err != nil || string(got) != result {
				t.Fatalf("GenerateJSON() = %q, %v, want %q", got, err, result)
			}
		} else if !errors.Is(err, provider.ErrInvalidStructuredOutput) || !strings.Contains(err.Error(), "\n応答JSON: ") || !strings.Contains(err.Error(), `"type":"text"`) {
			t.Fatalf("GenerateJSON() error = %v, want rejected text response in the error", err)
		}
	}
	if tools, texts := toolRequests.Load(), textRequests.Load(); tools != 4 || texts != 0 {
		t.Fatalf("API requests = tools:%d text:%d, want 4/0", tools, texts)
	}
}

func TestGenerateTextUsesNormalPathForChat(t *testing.T) {
	p := &structuredProviderMock{content: "chat"}
	client := structuredTestClient(p)

	got := client.GenerateText(context.Background(), []model.Message{{Role: model.RoleUser, Content: "hello"}}, prompts.Messages.System.Base, 100, nil, 0.5, "返信生成")
	if got != "chat" {
		t.Fatalf("GenerateText() = %q, want chat", got)
	}
	if p.structuredCalls != 0 || p.contentCalls != 1 {
		t.Fatalf("calls = structured:%d content:%d, want 0/1", p.structuredCalls, p.contentCalls)
	}
}

func TestStructuredOutputSchemas(t *testing.T) {
	for _, prompt := range []string{
		prompts.Messages.System.FactExtraction,
		prompts.Messages.System.FactQuery,
		prompts.Messages.System.IntentClassification,
		prompts.Messages.System.ImageGeneration,
	} {
		if schema := structuredOutputSchema(prompt); schema == nil {
			t.Fatalf("structuredOutputSchema(%q) = nil", prompt)
		}
	}
	if schema := structuredOutputSchema(prompts.Messages.System.Base); schema != nil {
		t.Fatalf("structuredOutputSchema(normal chat) = %#v, want nil", schema)
	}
}

func TestStructuredRequestRetriesTransientFailureWithoutTextFallback(t *testing.T) {
	const result = `{"target_candidates":[],"keys":[]}`
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if len(request.Tools) == 0 {
			t.Error("temporary API failure caused a text request")
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"retry"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_test","type":"message","role":"assistant","model":"test-model","content":[
			{"type":"tool_use","id":"tool_test","name":"submit_json_result","input":{"result":`+result+`}}
		],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()

	client, err := NewClient(&config.Config{
		LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1, LLMMaxRetries: 1,
		AnthropicBaseURL: server.URL, AnthropicAuthToken: "test-token", AnthropicModel: "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}

	got := generateJSONForTest(t.Context(), client, prompts.Messages.System.FactQuery)
	if got != result || calls.Load() != 2 {
		t.Fatalf("GenerateJSON = %q, API requests = %d, want %q and 2 requests", got, calls.Load(), result)
	}
}

func TestAnthropicEmptyOutputAtTokenLimitUsesText(t *testing.T) {
	const result = `[{"key":"archive","value":"通常生成"}]`
	for _, tc := range []struct {
		name, stopReason, content string
		wantText                  bool
	}{
		{"empty at token limit", "max_tokens", "[]", true},
		{"empty after ordinary stop", "end_turn", "[]", false},
		{"nonempty at token limit", "max_tokens", `[{"type":"text","text":"partial"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := `{"content":` + tc.content + `,"stop_reason":"` + tc.stopReason + `","usage":{"output_tokens":2048}}`
			var attempts []bool
			stubDefaultTransport(t, func(req *http.Request) (*http.Response, error) {
				var payload struct {
					Tools     []json.RawMessage
					MaxTokens int `json:"max_tokens"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				if payload.MaxTokens != 2048 {
					t.Errorf("max_tokens = %d, want 2048", payload.MaxTokens)
				}
				hasTools := len(payload.Tools) > 0
				attempts = append(attempts, hasTools)
				if hasTools {
					return stubResponse(req, http.StatusOK, "application/json", response), nil
				}
				plainResponse := `{"content":[{"type":"text","text":` + strconv.Quote(result) + `}],"stop_reason":"end_turn"}`
				return stubResponse(req, http.StatusOK, "application/json", plainResponse), nil
			})
			client, err := NewClient(&config.Config{
				LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1,
				AnthropicBaseURL: "https://openrouter.ai/api", AnthropicAuthToken: "test-token",
				AnthropicModel: "deepseek/deepseek-v3.2",
			})
			if err != nil {
				t.Fatal(err)
			}
			var got json.RawMessage
			err = client.GenerateJSON(t.Context(), []model.Message{{Role: model.RoleUser, Content: "archive"}},
				prompts.Messages.System.FactExtraction, 2048, "ファクトアーカイブ", &got)
			if tc.wantText {
				if err != nil || string(got) != result || len(attempts) != 2 || !attempts[0] || attempts[1] {
					t.Fatalf("result = %q, error = %v, tool requests = %v", got, err, attempts)
				}
			} else if err == nil || !strings.HasSuffix(err.Error(), "\n応答JSON: "+response) || len(attempts) != 1 || !attempts[0] {
				t.Fatalf("expected only the structured request and the raw response, error = %v, tool requests = %v", err, attempts)
			}
		})
	}
}

func TestAnthropicStructuredRequestHandlesOpenRouterResponses(t *testing.T) {
	const unavailable = `{"type":"error","error":{"type":"api_error","message":"Request failed: Unknown error.","error_type":"provider_unavailable"},"request_id":"gen-1796113605-R53Y06UMqeVsARaM8paK"}`
	const textResult = `{"id":"msg_Z4Jl4pYOUo2HvWm2yh7F","type":"message","role":"assistant","container":null,"content":[{"type":"text","text":"[]","citations":[]}],"model":"google/gemma-4-26b-a4b-it","stop_reason":"end_turn","stop_details":null,"stop_sequence":null,"usage":{"input_tokens":815,"output_tokens":2,"output_tokens_details":{"thinking_tokens":0},"cache_creation_input_tokens":null,"cache_read_input_tokens":null,"cache_creation":null,"inference_geo":null,"server_tool_use":null,"service_tier":null,"speed":"standard","cost":0.00010675,"is_byok":false,"cost_details":{"upstream_inference_cost":0.00010675,"upstream_inference_prompt_cost":0.00010595,"upstream_inference_completions_cost":8e-7}},"context_management":null,"provider":"Venice"}`
	for _, tc := range []struct {
		name, model, first, wantError string
		retries, wantRequests         int
	}{
		{"text is the result", "google/gemma-4-26b-a4b-it", textResult, "", 0, 1},
		{"retry unavailable provider", "deepseek/deepseek-v3.2", unavailable, "", 1, 2},
		{"keep unavailable provider response", "deepseek/deepseek-v3.2", unavailable, "provider_unavailable", 0, 1},
		{"keep invalid text response", "google/gemma-4-26b-a4b-it", strings.Replace(textResult, `"text":"[]"`, `"text":"invalid JSON"`, 1), "テキスト応答の検証失敗", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			stubDefaultTransport(t, func(req *http.Request) (*http.Response, error) {
				var payload struct{ Tools []json.RawMessage }
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				if len(payload.Tools) == 0 {
					t.Error("unexpected ordinary generation request")
				}
				requests++
				body := tc.first
				if requests == 2 {
					body = `{"type":"message","content":[{"type":"tool_use","name":"submit_json_result","input":{"result":[]}}],"stop_reason":"tool_use"}`
				}
				return stubResponse(req, http.StatusOK, "application/json", body), nil
			})
			client, err := NewClient(&config.Config{
				LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1, LLMMaxRetries: tc.retries,
				AnthropicBaseURL: "https://openrouter.ai/api", AnthropicAuthToken: "test-token", AnthropicModel: tc.model,
			})
			if err != nil {
				t.Fatal(err)
			}
			var got []model.Fact
			err = client.GenerateExtractedFacts(t.Context(), []model.Message{{Role: model.RoleUser, Content: "投稿"}}, 1024, "投稿ファクト抽出", &got)
			if requests != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", requests, tc.wantRequests)
			}
			if tc.wantError == "" {
				if err != nil || got == nil || len(got) != 0 {
					t.Fatalf("facts = %+v, error = %v, want an empty array", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) || !strings.Contains(err.Error(), "\n応答JSON: "+tc.first) {
				t.Fatalf("error = %v, want %q and the raw response", err, tc.wantError)
			}
		})
	}
}
