package bot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"claude_bot/internal/mastodon"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
	"claude_bot/internal/store"
)

const (
	factMaintenanceSchedule = "fact_maintenance"
	autoPostSchedule        = "auto_post"
	scheduleRetryInterval   = time.Minute
)

func (b *Bot) startFactMaintenanceLoop(ctx context.Context) {
	if b.factStore == nil {
		return
	}

	interval := time.Duration(b.config.FactMaintenanceIntervalHours) * time.Hour
	go b.runInWindowedLoop(ctx, interval, factMaintenanceSchedule, "ファクトメンテナンス", func(ctx context.Context) {
		if err := b.factService.PerformMaintenance(ctx); err != nil {
			log.Printf("ファクトメンテナンス失敗: %v", err)
		}

		if b.factCollector != nil {
			b.factCollector.DiscoverAndCollectPeerFacts(ctx)
		}
	}, windowJitter, true)
}

func (b *Bot) startAutoPostLoop(ctx context.Context) {
	if b.config.AutoPostIntervalHours <= 0 {
		return
	}

	interval := time.Duration(b.config.AutoPostIntervalHours) * time.Hour
	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "自動投稿", b.executeAutoPost, windowJitter, false)
}

func windowJitter(interval time.Duration) time.Duration {
	minutes := int64(interval / time.Minute)
	if minutes <= 0 {
		return 0
	}
	return time.Duration(time.Now().UnixNano()%minutes) * time.Minute
}

type jitterFunc func(interval time.Duration) time.Duration

func (b *Bot) runInWindowedLoop(ctx context.Context, interval time.Duration, scheduleID, taskName string, task func(context.Context), getJitter jitterFunc, notifySlack bool) {
	if interval <= 0 {
		return
	}
	log.Printf("%s実行間隔: %s", taskName, interval)
	for ctx.Err() == nil {
		next, err := b.advanceSchedule(ctx, interval, scheduleID, taskName, task, getJitter, notifySlack)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("%s周期予約失敗: %v", taskName, err)
			next = time.Now().Add(scheduleRetryInterval)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

func (b *Bot) advanceSchedule(ctx context.Context, interval time.Duration, scheduleID, taskName string, task func(context.Context), getJitter jitterFunc, notifySlack bool) (time.Time, error) {
	window, err := b.scheduleStore.Load(ctx, scheduleID)
	if err != nil {
		return time.Time{}, err
	}

	now := time.Now()
	if !window.RunAt.IsZero() {
		if window.RunAt.After(now) {
			b.announceSchedule(ctx, taskName, window.RunAt, false)
			return window.RunAt, nil
		}
		window.RunAt = time.Time{}
		if err := b.scheduleStore.Save(ctx, scheduleID, window); err != nil {
			return time.Time{}, err
		}
		go runScheduledTask(ctx, taskName, task)
		return window.NextReservationAt, nil
	}
	if window.NextReservationAt.After(now) {
		return window.NextReservationAt, nil
	}

	window = store.ScheduleWindow{
		RunAt:             now.Add(getJitter(interval)),
		NextReservationAt: now.Add(interval),
	}
	if err := b.scheduleStore.Save(ctx, scheduleID, window); err != nil {
		return time.Time{}, err
	}
	if window.RunAt.After(now) {
		b.announceSchedule(ctx, taskName, window.RunAt, notifySlack)
	}
	return window.RunAt, nil
}

func (b *Bot) announceSchedule(ctx context.Context, taskName string, execTime time.Time, notifySlack bool) {
	if loc, err := time.LoadLocation(b.config.Timezone); err == nil {
		execTime = execTime.In(loc)
	}
	displayTime := execTime.Format(DateTimeFormat)
	log.Printf("%s実行予定: %s", taskName, displayTime)
	if notifySlack {
		msg := fmt.Sprintf("📅 %s: %s に実行予定です", taskName, displayTime)
		b.slackClient.PostMessageAsync(ctx, msg)
	}
}

func runScheduledTask(ctx context.Context, taskName string, task func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("%sのパニックから復帰: %v", taskName, r)
		}
	}()
	if ctx.Err() == nil {
		task(ctx)
	}
}

func (b *Bot) executeAutoPost(ctx context.Context) {
	facts, err := b.factStore.GetRandomGeneralFactBundle(ctx, AutoPostFactCount)
	if err != nil {
		log.Printf("自動投稿用ファクト取得失敗: %v", err)
		return
	}
	if len(facts) == 0 {
		return
	}

	prompt := prompts.BuildAutoPostPrompt(facts)
	response := b.llmClient.GenerateAutoPost(ctx, prompt)

	if response != "" {
		status, err := b.mastodonClient.PostStatus(ctx, response, b.config.AutoPostVisibility)
		if err != nil {
			log.Printf("自動投稿失敗: %s、%v", autoPostExcerpt(response), err)
			return
		}

		postedText := b.mastodonClient.StripHTML(status.Content)
		postedText = strings.TrimSuffix(strings.TrimSpace(postedText), strings.TrimSpace(mastodon.BotTag))
		log.Printf("自動投稿: %s", autoPostExcerpt(postedText))

		displayName := status.Account.DisplayName
		if displayName == "" {
			displayName = status.Account.Username
		}
		baseFact := model.Fact{
			SourceID:           string(status.ID),
			Author:             status.Account.Acct,
			AuthorUserName:     displayName,
			SourceType:         model.SourceTypeSelf,
			SourceURL:          string(status.URL),
			PostAuthor:         status.Account.Acct,
			PostAuthorUserName: displayName,
			IsTrusted:          false,
		}
		go b.factService.ExtractAndSaveFacts(ctx, response, baseFact)
	}
}

func autoPostExcerpt(text string) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) > LogContentMaxChars {
		return string(runes[:LogContentMaxChars]) + "…"
	}
	return string(runes)
}
