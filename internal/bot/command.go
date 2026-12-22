package bot

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"claude_bot/internal/cli"
	"claude_bot/internal/config"
)

func RunCommand(args []string) error {
	flags := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	envFile := flags.String("env", "", "Path to the instance environment file (required)")
	readModel := flags.Bool("read-model", false, "Print the configured provider and model ID")
	setModel := flags.String("set-model", "", "Set the model ID in the instance file (provider and model ID)")
	if err := cli.Parse(flags, args); err != nil {
		return err
	}
	if *readModel && *setModel != "" {
		return errors.New("-read-model と -set-model は同時に指定できません")
	}
	modelSource, err := config.NewModelSource(*envFile, !*readModel && *setModel == "")
	if err != nil {
		return err
	}
	if *readModel {
		provider, modelID, err := modelSource.Read()
		if err != nil {
			return err
		}
		fmt.Println(provider, modelID)
		return nil
	}
	if *setModel != "" {
		provider, modelID, ok := strings.Cut(*setModel, " ")
		if !ok {
			return errors.New("-set-model にはプロバイダーとモデルIDを指定してください")
		}
		return modelSource.Set(provider, modelID)
	}

	if err := config.LoadEnvironment(*envFile); err != nil {
		return err
	}
	cfg, err := config.LoadConfig()
	if err != nil {
		return err
	}
	bot, err := NewBot(cfg)
	if err != nil {
		return err
	}
	defer bot.scheduleStore.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := modelSource.Watch(ctx, cfg.LLMProvider, cfg.ModelID(), bot.llmClient.SetModelID); err != nil {
		return fmt.Errorf("モデルファイル監視開始失敗: %w", err)
	}

	if err := bot.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("Bot停止エラー: %w", err)
	}
	log.Println("Bot停止")
	return nil
}
