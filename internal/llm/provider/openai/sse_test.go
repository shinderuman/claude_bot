package openai

import (
	"errors"
	"net/http"
	"testing"
)

func TestParseStreamError(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload string
		want    ResponsesError
	}{
		{
			name:    "top-level Responses error",
			payload: `{"type":"error","code":"subscription_sharing_unsupported_capability","message":"unsupported field","param":"temperature"}`,
			want:    ResponsesError{Event: streamErrorEventType, Code: "subscription_sharing_unsupported_capability", Message: "unsupported field", Param: "temperature"},
		},
		{
			name:    "nested error details stay together",
			payload: `{"type":"error","param":"outside","error":{"code":"` + codeUsageLimitExceeded + `","message":"plan usage stopped","param":null}}`,
			want:    ResponsesError{Event: streamErrorEventType, Code: codeUsageLimitExceeded, Message: "plan usage stopped"},
		},
		{
			name:    "type is not an error code",
			payload: `{"type":"error","status":429,"error":{"type":"usage_limit_reached","message":"other protocol"}}`,
			want:    ResponsesError{Event: streamErrorEventType, Message: "other protocol"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := parseStreamError(test.payload)
			var got *ResponsesError
			if !errors.As(err, &got) || *got != test.want {
				t.Fatalf("parseStreamError() = %+v, want %+v", err, &test.want)
			}
		})
	}
}

func TestResponsesErrorStatusForRecovery(t *testing.T) {
	for _, test := range []struct {
		status int
		code   string
		want   int
	}{
		{http.StatusOK, codeUsageLimitExceeded, http.StatusTooManyRequests},
		{http.StatusOK, "subscription_sharing_usage_unavailable", http.StatusServiceUnavailable},
		{http.StatusOK, "", 0},
		{http.StatusOK, "usage_limit_reached", 0},
		{http.StatusTooManyRequests, "", http.StatusTooManyRequests},
	} {
		failure := ResponsesError{StatusCode: test.status, Code: test.code}
		if got := failure.statusForRecovery(); got != test.want {
			t.Errorf("statusForRecovery() with HTTP %d and code %q = %d, want %d", test.status, test.code, got, test.want)
		}
	}
}
