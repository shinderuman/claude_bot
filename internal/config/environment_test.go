package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

func TestLoadEnvironmentPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("data", 0700); err != nil {
		t.Fatal(err)
	}

	instance := filepath.Join(dir, "instance.env")
	if err := os.WriteFile(instance, []byte("CLAUDE_BOT_TEST_OVERRIDE=instance\nCLAUDE_BOT_TEST_INSTANCE=instance\n"), 0600); err != nil {
		t.Fatal(err)
	}
	common := filepath.Join("data", ".env")
	if err := os.WriteFile(common, []byte("CLAUDE_BOT_TEST_OVERRIDE=common\nCLAUDE_BOT_TEST_INSTANCE=common\nCLAUDE_BOT_TEST_DEFAULT=common\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_BOT_TEST_OVERRIDE", "process")
	for _, name := range []string{"CLAUDE_BOT_TEST_INSTANCE", "CLAUDE_BOT_TEST_DEFAULT"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := LoadEnvironment(instance); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"CLAUDE_BOT_TEST_OVERRIDE": "process",
		"CLAUDE_BOT_TEST_INSTANCE": "instance",
		"CLAUDE_BOT_TEST_DEFAULT":  "common",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestLoadConfigReportsFirstInvalidValue(t *testing.T) {
	t.Setenv("LLM_PROVIDER", LLMProviderClaude)
	t.Setenv("LLM_TEMPERATURE", "warm")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "LLM_TEMPERATURE") {
		t.Fatalf("configuration error = %v", err)
	}
}

func TestLoadEnvironmentRequiresExplicitPath(t *testing.T) {
	if err := LoadEnvironment(""); err == nil {
		t.Fatal("loaded an environment file without an explicit path")
	}
}

func TestEnvironmentBooleanRequiresTrueOrFalse(t *testing.T) {
	const name = "CLAUDE_BOT_TEST_BOOLEAN"
	t.Setenv(name, "1")
	var env environmentReader
	if env.boolean(name) || env.err == nil {
		t.Fatal("accepted numeric boolean")
	}
}

func setCompleteEnvironment(t *testing.T, overrides map[string]string) {
	t.Helper()
	values, err := godotenv.Read("../../data/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	values["RUN_MAINTENANCE"] = "false"
	values["OPENAI_MODEL"] = ""
	values["OPENAI_CREDENTIAL_FILE"] = ""
	for key, value := range overrides {
		values[key] = value
	}
	for key, value := range values {
		t.Setenv(key, value)
	}
}

func TestLoadLLMTestConfigValidatesOpenAIProvider(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		want      string
	}{
		{
			name:      "missing model",
			overrides: map[string]string{"LLM_PROVIDER": "openai", "OPENAI_CREDENTIAL_FILE": "openai_credentials.json"},
			want:      "OPENAI_MODEL",
		},
		{
			name:      "missing credential file",
			overrides: map[string]string{"LLM_PROVIDER": "openai", "OPENAI_MODEL": "gpt-test"},
			want:      "OPENAI_CREDENTIAL_FILE",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setCompleteEnvironment(t, test.overrides)
			if _, err := LoadLLMTestConfig("../../data/.env.example"); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadLLMTestConfig() error = %v, want it to mention %s", err, test.want)
			}
		})
	}
}

func TestLoadLLMTestConfigUsesOpenAIFromCommonEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("data", 0700); err != nil {
		t.Fatal(err)
	}
	common := filepath.Join("data", ".env")
	if err := os.WriteFile(common, []byte("LLM_PROVIDER=openai\nOPENAI_MODEL=shared-model\nOPENAI_CREDENTIAL_FILE=/tmp/openai.json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	instance := filepath.Join("data", ".env.local")
	if err := os.WriteFile(instance, []byte("OPENAI_MODEL=local-model\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LLM_PROVIDER", "OPENAI_MODEL", "OPENAI_CREDENTIAL_FILE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LLM_TEMPERATURE", "not needed for OpenAI")
	cfg, err := LoadLLMTestConfig(instance)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLMProvider != LLMProviderOpenAI || cfg.OpenAIModel != "local-model" || cfg.OpenAICredentialFile != "/tmp/openai.json" {
		t.Fatalf("LLM test provider/model/credential = %q / %q / %q", cfg.LLMProvider, cfg.OpenAIModel, cfg.OpenAICredentialFile)
	}
}

func TestOpenAIBotKeepsConfiguredCollectionAndPosting(t *testing.T) {
	setCompleteEnvironment(t, map[string]string{
		"LLM_PROVIDER":              "openai",
		"OPENAI_MODEL":              "gpt-test",
		"OPENAI_CREDENTIAL_FILE":    "/tmp/openai_credentials.json",
		"GEMINI_MODEL":              "",
		"AUTO_POST_INTERVAL_HOURS":  "1",
		"ALLOW_REMOTE_USERS":        "false",
		"FACT_COLLECTION_ENABLED":   "true",
		"FACT_COLLECTION_FEDERATED": "true",
		"FACT_COLLECTION_HOME":      "true",
	})
	if _, err := LoadLLMTestConfig("../../data/.env.example"); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenAIModel != "gpt-test" || cfg.OpenAICredentialFile != "/tmp/openai_credentials.json" {
		t.Fatalf("OpenAI model and credential path = %q / %q", cfg.OpenAIModel, cfg.OpenAICredentialFile)
	}
	if cfg.AutoPostIntervalHours != 1 {
		t.Fatalf("AutoPostIntervalHours = %d, want 1", cfg.AutoPostIntervalHours)
	}
	if cfg.AllowRemoteUsers || !cfg.IsFederatedStreamingEnabled() || !cfg.FactCollectionHome {
		t.Fatal("OpenAI configuration changed the configured mention or collection settings")
	}
	t.Setenv("ALLOW_REMOTE_USERS", "true")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowRemoteUsers || !cfg.IsFederatedStreamingEnabled() {
		t.Fatal("OpenAI configuration must support remote users and fact collection together")
	}
}
