package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
)

type TestError struct {
	StatusCode int
	Message    string
}

func (e *TestError) Error() string {
	return fmt.Sprintf("%d: %s", e.StatusCode, e.Message)
}

type MockProvider struct {
	GenerateContentFunc func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error)
}

func (m *MockProvider) GenerateContent(ctx context.Context, _ string, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error) {
	if m.GenerateContentFunc != nil {
		return m.GenerateContentFunc(ctx, messages, systemPrompt, maxTokens, images, temperature)
	}
	return "mock response", "{}", nil
}

func (m *MockProvider) IsRetryable(err error) bool {
	var te *TestError
	if errors.As(err, &te) {
		return te.StatusCode >= http.StatusInternalServerError
	}
	return false
}

func (m *MockProvider) IsBadRequest(err error) bool {
	var te *TestError
	if errors.As(err, &te) {
		return te.StatusCode == http.StatusBadRequest
	}
	return false
}

func (m *MockProvider) IsRateLimited(err error) bool {
	var te *TestError
	if errors.As(err, &te) {
		return te.StatusCode == http.StatusTooManyRequests
	}
	return false
}

func TestClient_ConcurrencyLimit(t *testing.T) {
	cfg := &config.Config{
		LLMMaxConcurrency: 2,
		LLMMaxRetries:     5,
		LLMProvider:       "mock",
	}

	client := &Client{
		provider:  &MockProvider{},
		config:    cfg,
		semaphore: make(chan struct{}, cfg.LLMMaxConcurrency),
	}

	var activeCalls int32
	var maxActiveCalls int32

	mockP := &MockProvider{
		GenerateContentFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error) {
			current := atomic.AddInt32(&activeCalls, 1)

			max := atomic.LoadInt32(&maxActiveCalls)
			if current > max {
				atomic.StoreInt32(&maxActiveCalls, current)
			}

			time.Sleep(100 * time.Millisecond)

			atomic.AddInt32(&activeCalls, -1)
			return "response", "payload", nil
		},
	}
	client.provider = mockP

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client.GenerateText(context.Background(), nil, "", 100, nil, 0.0, "テスト生成")
		}()
	}
	wg.Wait()

	peak := atomic.LoadInt32(&maxActiveCalls)
	if peak > 2 {
		t.Errorf("Expected max active calls <= 2, got %d", peak)
	}
}

func TestClient_RetryLogic(t *testing.T) {
	cfg := &config.Config{
		LLMMaxConcurrency: 1,
		LLMMaxRetries:     5,
	}

	client := &Client{
		config:    cfg,
		semaphore: make(chan struct{}, 1),
	}

	callCount := 0
	mockP := &MockProvider{
		GenerateContentFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error) {
			callCount++
			if callCount <= 2 {
				return "", "{}", &TestError{StatusCode: http.StatusInternalServerError, Message: "Internal Server Error"}
			}
			return "success", "{}", nil
		},
	}
	client.provider = mockP

	start := time.Now()
	resp := client.GenerateText(context.Background(), nil, "", 100, nil, 0.0, "テスト生成")
	elapsed := time.Since(start)

	if resp != "success" {
		t.Errorf("Expected 'success', got %q", resp)
	}

	if callCount != 3 {
		t.Errorf("Expected 3 calls (2 failures + 1 success), got %d", callCount)
	}

	if elapsed < 3*time.Second {
		t.Errorf("Expected delay >= 3s, got %v", elapsed)
	}
}

func TestShortProfileResponseNotifiesBeforeSuccessfulRetry(t *testing.T) {
	const operation = "プロフィール生成"
	calls := 0
	client := structuredTestClient(&MockProvider{
		GenerateContentFunc: func(context.Context, []model.Message, string, int64, []model.Image, float64) (string, string, error) {
			calls++
			if calls == 1 {
				return "", "", fmt.Errorf("%w: 応答 %q", provider.ErrResponseTooShort, "短い")
			}
			return "successful profile", "", nil
		},
	})
	client.config.LLMMaxRetries = 1
	alerts := make(chan string, 1)
	previous := errorNotifier
	SetErrorNotifier(func(title, details, _ string) { alerts <- title + "\n" + details })
	t.Cleanup(func() { SetErrorNotifier(previous) })

	if got := client.GenerateText(t.Context(), nil, "", 100, nil, 0, operation); got != "successful profile" || calls != 2 {
		t.Fatalf("response = %q, calls = %d", got, calls)
	}
	select {
	case got := <-alerts:
		if !strings.HasPrefix(got, operation+"再試行\n") || !strings.Contains(got, "短い") {
			t.Fatalf("unexpected notification: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("short response notification was not sent")
	}
}

func TestClient_RateLimitNoRetry(t *testing.T) {
	cfg := &config.Config{
		LLMMaxConcurrency:              1,
		LLMMaxRetries:                  5,
		RateLimitNotifyIntervalMinutes: 60,
	}

	client := &Client{
		config:    cfg,
		semaphore: make(chan struct{}, 1),
	}

	callCount := 0
	mockP := &MockProvider{
		GenerateContentFunc: func(ctx context.Context, messages []model.Message, systemPrompt string, maxTokens int64, images []model.Image, temperature float64) (string, string, error) {
			callCount++
			return "", "{}", &TestError{StatusCode: http.StatusTooManyRequests, Message: "Too Many Requests"}
		},
	}
	client.provider = mockP

	start := time.Now()
	resp := client.GenerateText(context.Background(), nil, "", 100, nil, 0.0, "テスト生成")
	elapsed := time.Since(start)

	if resp != "" {
		t.Errorf("Expected empty response on 429, got %q", resp)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call (no retry on 429), got %d", callCount)
	}
	if elapsed >= 1*time.Second {
		t.Errorf("Expected no backoff delay on 429, got %v", elapsed)
	}
}

func TestGenerateTextLogsTimeoutWithOperation(t *testing.T) {
	for _, tt := range []struct {
		name string
		want string
		send roundTripFunc
	}{
		{name: "headers", want: "Client.Timeout exceeded while awaiting headers", send: func(*http.Request) (*http.Response, error) {
			return nil, errors.New("Client.Timeout exceeded while awaiting headers")
		}},
		{name: "body", want: "error reading response body: context deadline exceeded", send: func(req *http.Request) (*http.Response, error) {
			response := stubResponse(req, http.StatusOK, "application/json", "")
			response.Body = io.NopCloser(iotest.ErrReader(context.DeadlineExceeded))
			return response, nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stubDefaultTransport(t, tt.send)
			client, err := NewClient(&config.Config{
				LLMProvider: config.LLMProviderClaude, LLMMaxConcurrency: 1, AnthropicModel: "glm-test",
				AnthropicBaseURL: "https://api.z.ai/api/anthropic", AnthropicAuthToken: "test-token",
			})
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })

			client.GenerateText(t.Context(), nil, "", 100, nil, 0, "自動投稿文生成")
			if got := logs.String(); !strings.Contains(got, "自動投稿文生成失敗: ") || !strings.Contains(got, tt.want) || strings.Count(got, "\n") != 1 {
				t.Fatalf("log = %q, want one line with the operation and %q", got, tt.want)
			}
		})
	}
}

func TestClient_adjustForGemma(t *testing.T) {
	tests := []struct {
		name           string
		provider       string
		modelName      string
		messages       []model.Message
		systemPrompt   string
		expectSystem   string
		expectFirstMsg string
	}{
		{
			name:      "Should apply workaround: System prompt merged into user message",
			provider:  config.LLMProviderClaude,
			modelName: "google/gemma-3n-e2b-it:free",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt:   "You are a helpful assistant.",
			expectSystem:   "",
			expectFirstMsg: "System Instructions:\nYou are a helpful assistant.\n\nUser Message:\nHello",
		},
		{
			name:      "Should NOT apply workaround: Returns original messages",
			provider:  config.LLMProviderClaude,
			modelName: "claude-3-5-sonnet",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt:   "System",
			expectSystem:   "System",
			expectFirstMsg: "Hello",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				LLMProvider:    tt.provider,
				AnthropicModel: tt.modelName,
			}
			client := &Client{config: cfg}

			outMsgs, outSystem := client.adjustForGemma(tt.modelName, tt.messages, tt.systemPrompt)

			if outSystem != tt.expectSystem {
				t.Errorf("adjustForGemma() systemPrompt = %v, want %v", outSystem, tt.expectSystem)
			}

			if len(tt.messages) > 0 && len(outMsgs) > 0 {
				if outMsgs[0].Content != tt.expectFirstMsg {
					t.Errorf("adjustForGemma() first message content = %v, want %v", outMsgs[0].Content, tt.expectFirstMsg)
				}
			}
		})
	}
}

func TestClient_shouldApplyGemmaWorkaround(t *testing.T) {
	tests := []struct {
		name         string
		provider     string
		modelName    string
		messages     []model.Message
		systemPrompt string
		want         bool
	}{
		{
			name:      "Should apply: Claude + Gemma + SystemPrompt + UserMsg",
			provider:  config.LLMProviderClaude,
			modelName: "google/gemma-3n-e2b-it:free",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt: "System",
			want:         true,
		},
		{
			name:      "Should NOT apply: Non-Claude provider",
			provider:  config.LLMProviderGemini,
			modelName: "google/gemma-3n-e2b-it:free",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt: "System",
			want:         false,
		},
		{
			name:      "Should NOT apply: Non-Gemma model",
			provider:  config.LLMProviderClaude,
			modelName: "claude-3-5-sonnet",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt: "System",
			want:         false,
		},
		{
			name:      "Should NOT apply: Empty system prompt",
			provider:  config.LLMProviderClaude,
			modelName: "google/gemma-3n-e2b-it:free",
			messages: []model.Message{
				{Role: model.RoleUser, Content: "Hello"},
			},
			systemPrompt: "",
			want:         false,
		},
		{
			name:         "Should NOT apply: Empty messages",
			provider:     config.LLMProviderClaude,
			modelName:    "google/gemma-3n-e2b-it:free",
			messages:     []model.Message{},
			systemPrompt: "System",
			want:         false,
		},
		{
			name:      "Should NOT apply: First message not User",
			provider:  config.LLMProviderClaude,
			modelName: "google/gemma-3n-e2b-it:free",
			messages: []model.Message{
				{Role: model.RoleAssistant, Content: "Hi"},
			},
			systemPrompt: "System",
			want:         false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				LLMProvider:    tt.provider,
				AnthropicModel: tt.modelName,
			}
			client := &Client{config: cfg}

			got := client.shouldApplyGemmaWorkaround(tt.modelName, tt.messages, tt.systemPrompt)
			if got != tt.want {
				t.Errorf("shouldApplyGemmaWorkaround() = %v, want %v", got, tt.want)
			}
		})
	}
}
