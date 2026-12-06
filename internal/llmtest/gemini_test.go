package llmtest

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"claude_bot/internal/model"
	"claude_bot/internal/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/joho/godotenv"
)

func TestRunGeminiModesWithoutAnthropicToken(t *testing.T) {
	envPath, err := filepath.Abs("../../data/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := godotenv.Read(envPath)
	if err != nil {
		t.Fatal(err)
	}
	settings["LLM_PROVIDER"] = "gemini"
	settings["GEMINI_API_KEY"] = "gemini-test-key"
	settings["GEMINI_MODEL"] = "gemini-test"
	settings["ANTHROPIC_AUTH_TOKEN"] = ""
	settings["ENABLE_FACT_STORE"] = "false"
	settings["RUN_MAINTENANCE"] = "false"
	for key, value := range settings {
		t.Setenv(key, value)
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("data/facts.json", []byte("壊れたJSON"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("image.png", []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.Host != "generativelanguage.googleapis.com" || !strings.HasSuffix(req.URL.Path, "/gemini-test:generateContent") {
			t.Errorf("unexpected Gemini endpoint: %s", req.URL.Path)
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response := `{"candidates":[{"content":{"parts":[{"text":"Geminiの応答本文"}]}}]}`
		if bytes.Contains(body, []byte("target_candidates")) {
			response = `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"submit_json_result","args":{"result":{"target_candidates":["asmodeus"],"keys":["answer"]}}}}]}}]}`
		} else if bytes.Contains(body, []byte("submit_json_result")) {
			response = `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"submit_json_result","args":{"result":[{"target":"user","key":"answer","value":"Geminiの応答本文"}]}}}]}}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig.ServerName = server.Certificate().DNSNames[0]
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	previousTransport := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	for _, mode := range []string{"summary", "fact", "raw-image", "error", "response", "conversation"} {
		logs.Reset()
		before := requests.Load()
		args := []string{"-mode", mode, "-message", "test message"}
		if mode == "raw-image" {
			args = append(args, "-image", "image.png")
		}
		if err := Run(append(args, envPath)); err != nil || requests.Load() != before+1 {
			t.Fatalf("%s returned %v with %d requests\n%s", mode, err, requests.Load()-before, &logs)
		}
		if !strings.Contains(logs.String(), "Geminiの応答本文") {
			t.Fatalf("%s did not show the reply: %s", mode, &logs)
		}
		switch mode {
		case "response", "raw-image", "conversation":
			if !strings.Contains(logs.String(), "応答: Geminiの応答本文") {
				t.Fatalf("%s has a different reply format: %s", mode, &logs)
			}
		}
	}

	t.Setenv("ENABLE_FACT_STORE", "true")
	before := requests.Load()
	if err := Run([]string{"-mode", "summary", envPath}); err != nil || requests.Load() != before+1 {
		t.Fatalf("summary with facts enabled returned %v with %d requests", err, requests.Load()-before)
	}
	redis := miniredis.RunT(t)
	url := "redis://" + redis.Addr()
	t.Setenv("REDIS_URL", url)
	t.Setenv("REDIS_FACTS_KEY", "test:facts")
	factStore, err := store.NewRedisFactStore(url, "test:facts")
	if err != nil {
		t.Fatal(err)
	}
	defer factStore.Close()
	if err := factStore.Add(t.Context(), model.Fact{Target: "asmodeus", Key: "answer", Value: "Redisから読んだファクト"}); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	before = requests.Load()
	if err := Run([]string{"-mode", "response", envPath}); err != nil || requests.Load() != before+2 {
		t.Fatalf("response with Redis returned %v with %d requests\n%s", err, requests.Load()-before, &logs)
	}
	if !strings.Contains(logs.String(), "Redisから読んだファクト") {
		t.Fatalf("response did not use the Redis fact: %s", &logs)
	}
	if facts, err := factStore.GetAllFacts(t.Context()); err != nil || len(facts) != 1 {
		t.Fatalf("test response modified Redis: %v, %v", facts, err)
	}
}
