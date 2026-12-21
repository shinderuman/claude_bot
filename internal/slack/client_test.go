package slack

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"
)

func TestPostMessageTruncatesToOneNotification(t *testing.T) {
	const prefix = "[codexdroid] "
	const limit = 3900
	const codeBlockStart = "エラー\n```\n"
	const codeBlockEnd = "…\n```"
	longText := strings.Repeat("字", 5000)
	for _, tc := range []struct {
		name, message, want string
		errorChannel        bool
	}{
		{"short", "通知", prefix + "通知", false},
		{"at limit", strings.Repeat("a", limit-len(prefix)), prefix + strings.Repeat("a", limit-len(prefix)), false},
		{"over limit", strings.Repeat("a", limit-len(prefix)+1), prefix + strings.Repeat("a", limit-len(prefix)-1) + "…", false},
		{"multibyte", longText, prefix + strings.Repeat("字", limit-len(prefix)-1) + "…", false},
		{"emoji", strings.Repeat("🌟", 5000), prefix + strings.Repeat("🌟", limit-len(prefix)-1) + "…", false},
		{"error code block", codeBlockStart + longText + "\n```",
			prefix + codeBlockStart + strings.Repeat("字", limit-utf8.RuneCountInString(prefix+codeBlockStart+codeBlockEnd)) + codeBlockEnd, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				text := r.Form.Get("text")
				wantChannel := "Cnormal"
				if tc.errorChannel {
					wantChannel = "Cerror"
				}
				if r.Form.Get("channel") != wantChannel || text != tc.want || utf8.RuneCountInString(text) > limit || !utf8.ValidString(text) {
					t.Errorf("channel = %q, length = %d, want channel %q and length %d with expected text", r.Form.Get("channel"), utf8.RuneCountInString(text), wantChannel, utf8.RuneCountInString(tc.want))
				}
				_, _ = io.WriteString(w, `{"ok":true,"channel":"C12345","ts":"123.0"}`)
			}))
			defer server.Close()
			client := &Client{
				client:         slack.New("dummy-token", slack.OptionAPIURL(server.URL+"/")),
				channelID:      "Cnormal",
				errorChannelID: "Cerror",
				botUsername:    "codexdroid",
				enabled:        true,
			}
			post := client.PostMessage
			if tc.errorChannel {
				post = client.PostErrorMessage
			}
			if err := post(t.Context(), tc.message); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("requests = %d, want 1", got)
			}
		})
	}
}

func TestPostMessageRateLimit(t *testing.T) {
	for _, test := range []struct {
		name       string
		retryAfter string
		calls      int32
	}{
		{name: "retry succeeds", retryAfter: "0", calls: 2},
		{name: "retry would exceed deadline", retryAfter: "60", calls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", test.retryAfter)
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = io.WriteString(w, `{"ok":true,"channel":"C12345","ts":"123.0"}`)
			}))
			defer server.Close()

			client := &Client{
				client:    slack.New("dummy-token", slack.OptionAPIURL(server.URL+"/")),
				channelID: "C12345",
				enabled:   true,
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := client.PostMessage(ctx, "test message")
			if test.calls == 1 {
				var limited *slack.RateLimitedError
				if !errors.As(err, &limited) {
					t.Fatalf("PostMessage error = %v, want a rate limit error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != test.calls {
				t.Fatalf("requests = %d, want %d", got, test.calls)
			}
		})
	}
}
