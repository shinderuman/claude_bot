package bot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude_bot/internal/config"
	chat "claude_bot/internal/conversation"
	"claude_bot/internal/facts"
	"claude_bot/internal/llm"
	"claude_bot/internal/mastodon"
	"claude_bot/internal/model"
	"claude_bot/internal/siwc"

	"github.com/alicebob/miniredis/v2"
	gomastodon "github.com/mattn/go-mastodon"
)

type botTestTransport func(*http.Request) (*http.Response, error)

func (transport botTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func writeTestPlanCredential(t *testing.T) string {
	t.Helper()
	credentialFile := filepath.Join(t.TempDir(), "openai.json")
	if err := siwc.SaveCredential(credentialFile, &siwc.Credential{
		AccessToken: "test-plan-token", Scopes: []string{siwc.PlanUsageScope},
		ExpiresIn: 3600, SavedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	return credentialFile
}

func TestNewBotStartsChatGPTPlanWithRemoteUsersAndFactCollectionEnabled(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0700); err != nil {
		t.Fatal(err)
	}
	redis := miniredis.RunT(t)
	cfg := &config.Config{
		LLMProvider: config.LLMProviderOpenAI, OpenAIModel: "test-model",
		OpenAICredentialFile: writeTestPlanCredential(t), LLMMaxConcurrency: 1,
		RedisURL: "redis://" + redis.Addr(), RedisFactsKey: "test:facts",
		SessionFileName: "sessions.json", FactStoreFileName: "facts.json",
		AllowRemoteUsers: true, EnableFactStore: true,
		FactCollectionEnabled: true, FactCollectionFederated: true, FactCollectionHome: true,
	}
	bot, err := NewBot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.factStore.Close()
	defer bot.scheduleStore.Close()
	if bot.factCollector == nil {
		t.Fatal("configured fact collector was not initialized")
	}
}

func TestChatGPTPlanUsesExistingMastodonReplyRules(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0700); err != nil {
		t.Fatal(err)
	}
	credentialFile := writeTestPlanCredential(t)

	var requests, posts int
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	http.DefaultTransport = botTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost {
			return nil, fmt.Errorf("unexpected method: %s", req.Method)
		}
		contentType := "application/json"
		body := ""
		switch req.URL.String() {
		case siwc.OfficialAPIBaseURL + siwc.ResponsesPath:
			requests++
			if req.Header.Get("Authorization") != "Bearer test-plan-token" {
				return nil, fmt.Errorf("unexpected authorization for the Responses request")
			}
			contentType = "text/event-stream"
			reply := "お待ちしていました。"
			if requests == 1 {
				reply = `{"intent":"chat"}`
			}
			delta, err := json.Marshal(reply)
			if err != nil {
				return nil, err
			}
			body = fmt.Sprintf("data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n", delta)
		case "https://mastodon.test/api/v1/statuses":
			posts++
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			if req.PostForm.Get("in_reply_to_id") != "2" || req.PostForm.Get("status") != "@local お待ちしていました。" || req.PostForm.Get("visibility") != "direct" {
				return nil, fmt.Errorf("unexpected reply: %v", req.PostForm)
			}
			body = `{"id":"4","account":{"username":"testbot","acct":"testbot"}}`
		default:
			return nil, fmt.Errorf("unexpected request: %s", req.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {contentType}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	cfg := &config.Config{
		LLMProvider: config.LLMProviderOpenAI, OpenAIModel: "test-model",
		OpenAICredentialFile: credentialFile,
		MastodonServer:       "https://mastodon.test", BotUsername: "testbot",
		SessionFileName: "test-sessions.json", LLMMaxConcurrency: 1,
		BroadcastCommand: "!all", Timezone: "UTC", MaxPostChars: 480,
		ConversationMessageCompressThreshold: 20, ConversationMinKeepCount: 3,
	}
	history, err := chat.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bot := &Bot{
		config: cfg, history: history, llmClient: client,
		mastodonClient:    mastodon.NewClient(mastodon.Config{Server: cfg.MastodonServer, MaxPostChars: cfg.MaxPostChars}),
		factService:       facts.NewFactService(cfg, nil, client, nil, nil, nil),
		lastUserStatusMap: make(map[string]string),
	}

	local := gomastodon.Account{ID: "10", Acct: "local", Username: "local"}
	remote := gomastodon.Account{ID: "11", Acct: "local@remote.test", Username: "local"}
	bot.handleBroadcastCommand(t.Context(), &gomastodon.Status{ID: "1", Account: remote, Content: "!all こんにちは"}, "")
	events := make(chan gomastodon.Event, 2)
	for _, notification := range []*gomastodon.Notification{
		{Type: model.SourceTypeMention, Account: remote, Status: &gomastodon.Status{ID: "1", Account: remote, Content: "@testbot こんにちは"}},
		{Type: model.SourceTypeMention, Account: local, Status: &gomastodon.Status{ID: "2", Account: local, Content: "@testbot こんにちは", Visibility: "direct"}},
	} {
		events <- &gomastodon.NotificationEvent{Notification: notification}
	}
	close(events)
	bot.consumeUserStream(t.Context(), events)
	if requests != 2 || posts != 1 {
		t.Fatalf("Responses calls = %d, Mastodon posts = %d, want 2 and 1 for the local account", requests, posts)
	}
}
