package bot

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"claude_bot/internal/config"
	"claude_bot/internal/facts"
	"claude_bot/internal/llm"
	"claude_bot/internal/mastodon"
	"claude_bot/internal/model"
	"claude_bot/internal/store"
)

func TestAutoPostLogShowsPublishedText(t *testing.T) {
	const posted = "公開された本文です。"
	const generated = "生成リクエストの応答です。"
	longParagraph := strings.Repeat("続", 45)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages":
			var request struct {
				System []struct {
					Text string `json:"text"`
				} `json:"system"`
				Messages []struct {
					Role    string `json:"role"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"messages"`
				MaxTokens   int64   `json:"max_tokens"`
				Temperature float64 `json:"temperature"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			} else {
				if len(request.System) != 1 || !strings.Contains(request.System[0].Text, "投稿本文だけを出力してください") || strings.Contains(request.System[0].Text, "【応答バランス指示】") {
					t.Errorf("unexpected system prompt: %+v", request.System)
				}
				if len(request.Messages) != 1 || request.Messages[0].Role != model.RoleUser || len(request.Messages[0].Content) != 1 || request.Messages[0].Content[0].Text != "【情報源】\n\n\n【内容】\n- topic: fact\n" {
					t.Errorf("unexpected auto-post input: %+v", request.Messages)
				}
				if request.MaxTokens != 500 || request.Temperature != 0.7 {
					t.Errorf("generation settings changed: max_tokens=%d, temperature=%v", request.MaxTokens, request.Temperature)
				}
			}
			_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"`+generated+`"}]}`)
		case "/api/v1/statuses":
			if got := r.FormValue("status"); got != generated+mastodon.BotTag {
				t.Errorf("post = %q, want generated text with bot tag", got)
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"id": "123", "content": "<p>" + posted + "<br>" + longParagraph + "</p><p>#bot</p>",
			}); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := &config.Config{
		LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1,
		AnthropicBaseURL: server.URL, AnthropicAuthToken: "test-token", AnthropicModel: "test-model",
		MaxPostChars: 500, AutoPostVisibility: "unlisted", LLMTemperature: 0.7,
	}
	llmClient, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	memory := store.NewMemoryFactStore()
	if err := memory.Add(t.Context(), model.Fact{Target: model.GeneralTarget, Key: "topic", Value: "fact"}); err != nil {
		t.Fatal(err)
	}
	factStore := store.NewFactStore(memory, "")
	b := &Bot{
		config: cfg, llmClient: llmClient, factStore: factStore,
		factService:    facts.NewFactService(cfg, factStore, llmClient, nil, nil, nil),
		mastodonClient: mastodon.NewClient(mastodon.Config{Server: server.URL, MaxPostChars: cfg.MaxPostChars}),
	}

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	b.executeAutoPost(t.Context())

	want := "自動投稿: " + string([]rune(posted + " " + longParagraph)[:LogContentMaxChars]) + "…"
	if !strings.HasSuffix(logs.String(), want+"\n") || strings.Count(logs.String(), "\n") != 1 {
		t.Fatalf("log output = %q, want one line ending with %q", logs.String(), want)
	}
}
