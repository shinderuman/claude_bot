package prompts

import (
	"fmt"
	"strings"

	"claude_bot/internal/config"
)

func BuildSystemPrompt(cfg *config.Config, sessionSummary, relevantFacts, botProfile string, includeCharacterPrompt bool, priority float64) string {
	var prompt strings.Builder
	prompt.WriteString(Messages.System.Base)

	if cfg.BotUsername != "" {
		fmt.Fprintf(&prompt, "\nあなたのMastodon IDは @%s です。\n\n", cfg.BotUsername)
	}

	if includeCharacterPrompt {
		charWeight, factWeight := characterWeights(priority)

		weightInstruction := fmt.Sprintf(`【応答バランス指示】
あなたのキャラクター設定: %d%% / データベースの事実情報: %d%%
この比率に応じて、キャラクター性と関連する記憶を取り上げる詳しさを調整してください。自己認識（一人称、名前、性格、経歴、能力）は常にキャラクター設定に従い、他者と混同しないでください。`, charWeight, factWeight)

		prompt.WriteString(weightInstruction + "\n\n")
	}

	characterPart := ""
	if includeCharacterPrompt {
		var sb strings.Builder
		sb.WriteString(cfg.CharacterPrompt)
		sb.WriteString("\n\n")

		if botProfile != "" {
			truncatedProfile := truncateFactsByPriority(botProfile, priority, includeCharacterPrompt)
			sb.WriteString("【現在の自己認識（学習済みプロファイル）】\n")
			sb.WriteString(truncatedProfile)
			sb.WriteString("\n\n")
		}
		if cfg.MaxPostChars > 0 {
			fmt.Fprintf(&sb, Messages.System.ReplyLength, cfg.MaxPostChars)
			sb.WriteByte(' ')
		}
		sb.WriteString(Messages.System.ReplyFormatting)
		characterPart = sb.String()
	}

	factsPart := ""
	if relevantFacts != "" {
		factsContent := truncateFactsByPriority(relevantFacts, priority, includeCharacterPrompt)
		factsPart = Messages.System.KnowledgeBase + factsContent + "\n\n"
	}

	sessionPart := ""
	if sessionSummary != "" {
		sessionPart = Messages.System.SessionSummary + sessionSummary + "\n\n"
	}

	prompt.WriteString(sessionPart)

	if priority < 0.5 {
		if characterPart != "" {
			prompt.WriteString(characterPart)
			prompt.WriteString("\n\n")
		}
		if factsPart != "" {
			prompt.WriteString(factsPart)
			prompt.WriteString("\n\n")
		}
	} else {
		if factsPart != "" {
			prompt.WriteString(factsPart)
			prompt.WriteString("\n\n")
		}
		if characterPart != "" {
			prompt.WriteString(characterPart)
			prompt.WriteString("\n\n")
		}
	}

	return prompt.String()
}
