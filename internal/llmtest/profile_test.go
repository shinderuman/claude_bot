package llmtest

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claude_bot/internal/config"
)

func TestRunProfileUpdateUsesConfiguredPostLimit(t *testing.T) {
	cfg := &config.Config{MaxPostChars: 480, Timezone: "UTC", AutoPostVisibility: "unlisted"}
	if err := runProfileUpdate(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestRunProfileWithoutLLMCredentials(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("LLM_PROVIDER", "openai")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("OPENAI_CREDENTIAL_FILE", filepath.Join(dir, "missing.json"))
	for _, key := range []string{"MAX_POST_CHARS", "TIMEZONE", "AUTO_POST_VISIBILITY", "ALLOW_REMOTE_USERS"} {
		t.Setenv(key, "")
	}
	envPath := filepath.Join(dir, "profile.env")
	if err := os.WriteFile(envPath, []byte("LLM_PROVIDER=openai\nOPENAI_MODEL=test-profile-model\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("OPENAI_MODEL"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	t.Cleanup(func() { log.SetOutput(previous) })
	log.SetOutput(&logs)
	if err := Run([]string{"-mode", "profile", envPath}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "test-profile-model") {
		t.Fatal("the profile update did not include the configured OpenAI model")
	}
}
