package prompts

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/model"

	"github.com/mattn/go-mastodon"
)

func TestBuildDailySummaryPrompt_Timezone(t *testing.T) {
	jst, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("failed to load location: %v", err)
	}

	utcTime := time.Date(2023, 12, 8, 15, 0, 0, 0, time.UTC)

	statuses := []*mastodon.Status{
		{
			Content:   "Test Content",
			CreatedAt: utcTime,
		},
	}

	targetDateStr := "2023/12/09"
	userRequest := ""

	prompt := BuildDailySummaryPrompt(statuses, targetDateStr, userRequest, jst)

	expectedTimeStr := "00:00"
	if !strings.Contains(prompt, expectedTimeStr) {
		t.Errorf("prompt should contain formatted JST time %q, but got:\n%s", expectedTimeStr, prompt)
	}

	unexpectedTimeStr := "15:00"
	if strings.Contains(prompt, unexpectedTimeStr) {
		t.Errorf("prompt should NOT contain UTC time %q, but got:\n%s", unexpectedTimeStr, prompt)
	}
}

func TestBuildSystemPromptPreservesConfiguredReplyConstraints(t *testing.T) {
	for _, provider := range []string{config.LLMProviderClaude, config.LLMProviderGemini, config.LLMProviderOpenAI} {
		t.Run(provider, func(t *testing.T) {
			cfg := &config.Config{LLMProvider: provider, MaxPostChars: 120}
			prompt := BuildSystemPrompt(cfg, "", "", "", true, 1)
			if !strings.Contains(prompt, "返答は120文字以内に収めます。 強調表示は禁止です。") {
				t.Fatalf("reply constraints changed: %q", prompt)
			}
		})
	}
}

func TestBuildAutoPostSystemPrompt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		priority float64
		maxChars int
		balance  string
		length   string
	}{
		{"default limit", 0.3, 480, "キャラクター性30%、事実情報70%", "130文字以内"},
		{"smaller limit", 1, 100, "キャラクター性100%、事実情報0%", "100文字以内"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{CharacterPrompt: "CharacterPrompt", CharacterPriority: tc.priority, MaxPostChars: tc.maxChars}
			prompt := BuildAutoPostSystemPrompt(cfg)
			for _, want := range []string{Messages.System.Base, cfg.CharacterPrompt, tc.balance, tc.length, Messages.System.ReplyFormatting, "投稿本文だけを出力してください", "ハッシュタグは含めないでください", "メンションは含めないでください"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("missing instruction: %q", want)
				}
			}
			for _, unwanted := range []string{"【応答バランス指示】", "【データベースの記憶候補】", "【過去の会話要約】", "#bot"} {
				if strings.Contains(prompt, unwanted) {
					t.Errorf("unexpected conversation instruction: %q", unwanted)
				}
			}
		})
	}
}

func TestBuildAutoPostPromptContainsFacts(t *testing.T) {
	facts := []model.Fact{
		{TargetUserName: "記事A", Key: "土星", Value: "環がある"},
		{TargetUserName: "記事B", Key: "火星", Value: "衛星がある"},
	}
	want := "【内容】\n- 土星: 環がある\n- 火星: 衛星がある\n"
	if got := BuildAutoPostPrompt(facts); got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
}

func TestBuildTimelineSystemPromptUsesPostLog(t *testing.T) {
	cfg := &config.Config{CharacterPrompt: "CharacterPrompt", CharacterPriority: 0.3, MaxPostChars: 480}
	prompt := BuildTimelineSystemPrompt(cfg)
	for _, want := range []string{cfg.CharacterPrompt, "キャラクター性30%、投稿ログの情報70%", "ログにない出来事、補足知識、自己紹介は加えないでください", "返答は480文字以内", Messages.System.ReplyFormatting} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing instruction: %q", want)
		}
	}
	for _, unwanted := range []string{"【応答バランス指示】", "【データベースの記憶候補】", "【過去の会話要約】"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("unexpected conversation instruction: %q", unwanted)
		}
	}
}

func TestActionReplyPromptsSeparateCharacterAndResult(t *testing.T) {
	const character = "独自のキャラクター設定"
	const target = "observer@example.com"
	const image = "青い円を描いて"
	system := BuildActionReplySystemPrompt(character)
	if !strings.Contains(system, character) || !strings.Contains(system, "返信本文だけを出力してください") {
		t.Fatalf("unexpected system prompt: %q", system)
	}
	for _, tc := range []struct{ prompt, want string }{
		{fmt.Sprintf(Templates.FollowResponse, target), "あなたから @" + target + " へのフォローが完了"},
		{fmt.Sprintf(Templates.FollowResponseAlready, target), "あなたから @" + target + " へのフォローは既に完了"},
		{BuildImageGenerationReplyPrompt(image), image},
	} {
		if !strings.Contains(tc.prompt, tc.want) || strings.Contains(tc.prompt, character) || strings.Contains(tc.prompt, "%!") {
			t.Errorf("unexpected action reply input: %q", tc.prompt)
		}
	}
}

func TestFactPromptsPreserveInputAndTarget(t *testing.T) {
	const author = "user@example.com"
	const authorName = "投稿者"
	const botUsername = "testbot"
	const message = "私は天体観測が好きです"
	const factFormat = `"key":"attribute","value":"事実1"},{"target":"対象","target_username":"表示名","key":"preference","value":"事実2"}`
	facts := []model.Fact{{Target: author, TargetUserName: authorName, Key: "preference", Value: message}}
	for _, tc := range []struct {
		name   string
		prompt string
		want   []string
	}{
		{"extraction", BuildFactExtractionPrompt(authorName, author, message, botUsername, false), []string{authorName, author, message, factFormat}},
		{"trusted extraction", BuildFactExtractionPrompt(authorName, author, message, botUsername, true), []string{authorName, author, message, botUsername, factFormat}},
		{"query", BuildFactQueryPrompt(authorName, author, message), []string{authorName, author, message, "target_candidates", "keys"}},
		{"summary extraction", BuildSummaryFactExtractionPrompt(message, author), []string{author, message, factFormat}},
		{"URL extraction", BuildURLContentFactExtractionPrompt(message), []string{message, model.GeneralTarget, "target_username", factFormat}},
		{"archive", BuildFactArchivingPrompt(facts), []string{author, authorName, "preference", message, factFormat}},
		{"consolidation", BuildFactConsolidationPrompt(message, botUsername), []string{message, botUsername, factFormat}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, want := range tc.want {
				if !strings.Contains(tc.prompt, want) {
					t.Errorf("missing input %q", want)
				}
			}
			if strings.Contains(tc.prompt, "%!") {
				t.Errorf("invalid format in prompt: %q", tc.prompt)
			}
		})
	}
	if strings.Contains(BuildFactExtractionPrompt(authorName, author, message, botUsername, false), botUsername) {
		t.Error("untrusted extraction contains trusted target instruction")
	}
}

func TestBuildSystemPrompt_AnalogPriority(t *testing.T) {
	cfg := &config.Config{
		BotUsername:     "testbot",
		CharacterPrompt: "CharacterPrompt",
		MaxPostChars:    500,
	}

	tests := []struct {
		name                   string
		includeCharacterPrompt bool
		priority               float64
		wantEffect             string
		wantMissing            string
		wantOrdering           bool
	}{
		{
			name:                   "Priority 0.1 (Fact Focused)",
			includeCharacterPrompt: true,
			priority:               0.1,
			wantEffect:             "あなたのキャラクター設定: 10% / データベースの事実情報: 90%",
			wantOrdering:           true,
		},
		{
			name:                   "Priority 0.9 (Character Focused)",
			includeCharacterPrompt: true,
			priority:               0.9,
			wantEffect:             "あなたのキャラクター設定: 90% / データベースの事実情報: 10%",
			wantOrdering:           true,
		},
		{
			name:                   "Summary Mode (No Character Prompt)",
			includeCharacterPrompt: false,
			priority:               0.0,
			wantMissing:            "【応答バランス指示】",
			wantOrdering:           false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prompt := BuildSystemPrompt(cfg, "SessionSummary", "Facts", "", tt.includeCharacterPrompt, tt.priority)

			if tt.wantEffect != "" {
				if !strings.Contains(prompt, tt.wantEffect) {
					t.Errorf("Prompt missing expected instruction.\nExpected: %q\nGot prompt starting with: %q", tt.wantEffect, prompt[:100])
				}
			}

			if tt.wantMissing != "" {
				if strings.Contains(prompt, tt.wantMissing) {
					t.Errorf("Prompt contains forbidden instruction.\nForbidden: %q\nGot prompt starting with: %q", tt.wantMissing, prompt[:100])
				}
			}

			if tt.wantOrdering {
				idxChar := strings.Index(prompt, "CharacterPrompt")
				idxFact := strings.Index(prompt, Messages.System.KnowledgeBase)

				if idxChar == -1 || idxFact == -1 {
					t.Errorf("Expected both Character and Fact parts to be present for ordering check. CharIdx: %d, FactIdx: %d", idxChar, idxFact)
				} else {
					if tt.priority < 0.5 {
						if idxFact < idxChar {
							t.Errorf("Ordering mismatch for priority %.1f (Fact Focused).\nExpected Facts AFTER Character (Recency Bias).\nGot: Fact at %d, Character at %d", tt.priority, idxFact, idxChar)
						}
					} else {
						if idxChar < idxFact {
							t.Errorf("Ordering mismatch for priority %.1f (Character Focused).\nExpected Character AFTER Facts (Recency Bias).\nGot: Character at %d, Fact at %d", tt.priority, idxChar, idxFact)
						}
					}
				}
			}
		})
	}
}

func TestBuildSystemPrompt_FactsTruncation(t *testing.T) {
	cfg := &config.Config{
		BotUsername:     "testbot",
		CharacterPrompt: "CharacterPrompt",
		MaxPostChars:    500,
	}

	longFacts := strings.Repeat("a", 1000)

	tests := []struct {
		name                   string
		priority               float64
		includeCharacterPrompt bool
		wantLengthOrder        string
		expectedRatio          float64
	}{
		{
			name:                   "Priority 0.1 (Facts 90%) - High Retention",
			priority:               0.1,
			includeCharacterPrompt: true,
			expectedRatio:          0.9,
		},
		{
			name:                   "Priority 0.9 (Facts 10%) - Low Retention",
			priority:               0.9,
			includeCharacterPrompt: true,
			expectedRatio:          0.1,
		},
	}

	var lenLowPriority int
	var lenHighPriority int

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prompt := BuildSystemPrompt(cfg, "", longFacts, "", tt.includeCharacterPrompt, tt.priority)

			currentLen := len(prompt)
			switch tt.priority {
			case 0.1:
				lenLowPriority = currentLen
			case 0.9:
				lenHighPriority = currentLen
			}
		})
	}

	if lenHighPriority >= lenLowPriority {
		t.Errorf("Expected prompt with Priority 0.9 (Low Facts) to be shorter than Priority 0.1. Got P0.9=%d, P0.1=%d", lenHighPriority, lenLowPriority)
	}

}

func TestBuildSystemPrompt_ProfileTruncation(t *testing.T) {
	cfg := &config.Config{
		BotUsername:     "testbot",
		CharacterPrompt: "CharacterPrompt",
		MaxPostChars:    500,
	}

	longProfile := strings.Repeat("ProfileInfo ", 100)

	tests := []struct {
		name     string
		priority float64
	}{
		{
			name:     "Priority 0.9 (Profile Truncated)",
			priority: 0.9,
		},
		{
			name:     "Priority 0.0 (Profile Retained)",
			priority: 0.0,
		},
	}

	var truncatedLen int
	var fullLen int

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prompt := BuildSystemPrompt(cfg, "", "", longProfile, true, tt.priority)

			isTruncated := strings.Contains(prompt, "... (truncated)")

			if tt.priority == 0.9 {
				truncatedLen = len(prompt)
				if !isTruncated {
					t.Errorf("Expected truncated profile at Priority 0.9, but marker not found")
				}
			} else {
				fullLen = len(prompt)
				if isTruncated {
					t.Errorf("Expected full profile at Priority 0.1, but truncation marker found")
				}
			}
		})
	}

	if truncatedLen >= fullLen {
		t.Errorf("Expected truncated prompt (len=%d) to be shorter than full prompt (len=%d)", truncatedLen, fullLen)
	}
}
