package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/llm"
	"claude_bot/internal/model"
	"claude_bot/internal/util"
)

func TestModelUpdateAffectsNewGenerationsOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	envFile := filepath.Join(t.TempDir(), ".env.claude")
	const initial = "LLM_PROVIDER=claude\nANTHROPIC_DEFAULT_MODEL=old-model\nAUTO_POST_INTERVAL_HOURS=1\n"
	if err := os.WriteFile(envFile, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	requests := make(chan string, 4)
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body.Model
		w.Header().Set("Content-Type", "application/json")
		if count.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"test retry"}}`)
			return
		}
		fmt.Fprint(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"reply"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	cfg := &config.Config{
		LLMProvider: config.LLMProviderClaude, AnthropicAuthToken: "test-token",
		AnthropicBaseURL: server.URL, AnthropicModel: "old-model",
		LLMMaxConcurrency: 1, LLMMaxRetries: 1, AutoPostIntervalHours: 1,
	}
	client, err := llm.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	source, err := config.NewModelSource(envFile, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	applied := make(chan string, 2)
	if err := source.Watch(ctx, cfg.LLMProvider, cfg.ModelID(), func(id string) {
		client.SetModelID(id)
		applied <- id
	}); err != nil {
		t.Fatal(err)
	}

	next := func(values <-chan string) string {
		t.Helper()
		select {
		case value := <-values:
			return value
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return ""
		}
	}
	generate := func() string {
		return client.GenerateText(ctx, []model.Message{{Role: model.RoleUser, Content: "hello"}}, "", 100, nil, 0, "テスト生成")
	}
	done := make(chan string, 1)
	go func() { done <- generate() }()
	if got := next(requests); got != "old-model" {
		t.Fatalf("first request used %q", got)
	}

	const otherSettings = "LLM_PROVIDER=claude\nANTHROPIC_DEFAULT_MODEL=old-model\nAUTO_POST_INTERVAL_HOURS=3\n"
	if err := util.WriteFileAtomically(envFile, []byte(otherSettings)); err != nil {
		t.Fatal(err)
	}
	if err := RunCommand([]string{"-env", envFile, "-set-model", "claude new-model"}); err != nil {
		t.Fatal(err)
	}
	if id := next(applied); id != "new-model" {
		t.Fatalf("applied model = %q", id)
	}
	if reply := next(done); reply != "reply" {
		t.Fatalf("old generation returned %q", reply)
	}
	if got := next(requests); got != "old-model" {
		t.Fatalf("retry used %q", got)
	}
	if reply := generate(); reply != "reply" {
		t.Fatalf("new generation returned %q", reply)
	}
	if got := next(requests); got != "new-model" {
		t.Fatalf("new request used %q", got)
	}
	if cfg.AutoPostIntervalHours != 1 || cfg.AnthropicModel != "old-model" {
		t.Fatalf("startup config changed: interval = %d, model = %q", cfg.AutoPostIntervalHours, cfg.AnthropicModel)
	}
}

func TestSetModelRejectsDifferentProvider(t *testing.T) {
	t.Chdir(t.TempDir())
	path := ".env.foo"
	const original = "LLM_PROVIDER=claude\nANTHROPIC_DEFAULT_MODEL=old-model\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RunCommand([]string{"-env", path, "-set-model", "openai new-model"}); err == nil {
		t.Fatal("accepted a different provider")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Fatalf("file changed: %v", err)
	}
}
