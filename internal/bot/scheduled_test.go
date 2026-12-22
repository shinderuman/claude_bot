package bot

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/slack"
	"claude_bot/internal/store"

	"github.com/alicebob/miniredis/v2"
)

func newTestBot(t *testing.T, redisURL, username string) *Bot {
	t.Helper()
	schedules, err := store.NewScheduleStore(redisURL, username)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schedules.Close() })
	return &Bot{
		config:        &config.Config{Timezone: "UTC", BotUsername: username},
		slackClient:   slack.NewClient("", "", "", ""),
		scheduleStore: schedules,
	}
}

func TestBot_runInWindowedLoop_Basic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var executionCount int32
	interval := 50 * time.Millisecond

	task := func(ctx context.Context) {
		atomic.AddInt32(&executionCount, 1)
	}

	b := newTestBot(t, "redis://"+miniredis.RunT(t).Addr(), "testbot")

	mockJitterZero := func(time.Duration) time.Duration { return 0 }

	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "BasicTest", task, mockJitterZero, false)

	time.Sleep(120 * time.Millisecond)
	cancel()

	count := atomic.LoadInt32(&executionCount)
	if count < 3 {
		t.Errorf("Expected at least 3 executions (Immediate + 2 Ticks), got %d", count)
	}
}

func TestBot_runInWindowedLoop_Cancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var executionCount int32
	interval := 50 * time.Millisecond

	task := func(ctx context.Context) {
		atomic.AddInt32(&executionCount, 1)
	}

	b := newTestBot(t, "redis://"+miniredis.RunT(t).Addr(), "testbot")
	mockJitterZero := func(time.Duration) time.Duration { return 0 }

	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "CancelTest", task, mockJitterZero, false)

	time.Sleep(10 * time.Millisecond)
	cancel()

	time.Sleep(100 * time.Millisecond)

	initialCount := atomic.LoadInt32(&executionCount)

	time.Sleep(100 * time.Millisecond)
	finalCount := atomic.LoadInt32(&executionCount)

	if finalCount != initialCount {
		t.Errorf("Loop continued after cancellation. Init: %d, Final: %d", initialCount, finalCount)
	}
}

func TestBot_runInWindowedLoop_Overrun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var executionCount int32
	interval := 50 * time.Millisecond

	task := func(ctx context.Context) {
		atomic.AddInt32(&executionCount, 1)
		time.Sleep(90 * time.Millisecond)
	}

	b := newTestBot(t, "redis://"+miniredis.RunT(t).Addr(), "testbot")
	mockJitterZero := func(time.Duration) time.Duration { return 0 }
	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "OverrunTest", task, mockJitterZero, false)

	time.Sleep(220 * time.Millisecond)
	cancel()

	count := atomic.LoadInt32(&executionCount)
	if count < 4 {
		t.Errorf("Expected at least 4 overlapping executions, got %d", count)
	}
}

func TestBot_runInWindowedLoop_PanicRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var executionCount int32
	interval := 50 * time.Millisecond

	wg := sync.WaitGroup{}
	wg.Add(3)

	task := func(ctx context.Context) {
		current := atomic.AddInt32(&executionCount, 1)
		wg.Done()

		if current == 2 {
			panic("simulated panic")
		}
	}

	b := newTestBot(t, "redis://"+miniredis.RunT(t).Addr(), "testbot")
	mockJitterZero := func(time.Duration) time.Duration { return 0 }

	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "PanicTest", task, mockJitterZero, false)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Errorf("Timed out waiting for executions. Count: %d", atomic.LoadInt32(&executionCount))
	}

	count := atomic.LoadInt32(&executionCount)
	if count < 3 {
		t.Errorf("Loop died after panic? Count: %d", count)
	}
}

func TestBot_runInWindowedLoop_CancelDuringRandomWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var executionCount int32
	interval := 100 * time.Millisecond

	mockJitterLarge := func(time.Duration) time.Duration { return 90 * time.Millisecond }

	task := func(ctx context.Context) {
		atomic.AddInt32(&executionCount, 1)
	}

	b := newTestBot(t, "redis://"+miniredis.RunT(t).Addr(), "testbot")
	go b.runInWindowedLoop(ctx, interval, autoPostSchedule, "RandomWaitCancel", task, mockJitterLarge, false)

	time.Sleep(40 * time.Millisecond)
	cancel()

	time.Sleep(100 * time.Millisecond)

	count := atomic.LoadInt32(&executionCount)
	if count > 0 {
		t.Errorf("Task ran despite cancellation during random wait! Count: %d", count)
	}
}

func TestWindowedLoopKeepsReservationUntilNextWindow(t *testing.T) {
	const (
		oldInterval = 2400 * time.Millisecond
		oldJitter   = 1800 * time.Millisecond
		newInterval = 1200 * time.Millisecond
		newJitter   = 900 * time.Millisecond
	)
	redisURL := "redis://" + miniredis.RunT(t).Addr()
	runs := make(chan time.Time, 4)
	task := func(context.Context) { runs <- time.Now() }

	start := func(b *Bot, interval time.Duration, jitter jitterFunc) func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.runInWindowedLoop(ctx, interval, factMaintenanceSchedule, "ファクトメンテナンス", task, jitter, false)
		}()
		stop := func() {
			cancel()
			<-done
		}
		t.Cleanup(stop)
		return stop
	}
	waitForWindow := func(b *Bot, after time.Time) store.ScheduleWindow {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			window, err := b.scheduleStore.Load(t.Context(), factMaintenanceSchedule)
			if err != nil {
				t.Fatal(err)
			}
			if window.NextReservationAt.After(after) {
				return window
			}
			select {
			case <-deadline:
				t.Fatal("周期予約が保存されませんでした")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}

	first := newTestBot(t, redisURL, "testbot")
	stopFirst := start(first, oldInterval, func(time.Duration) time.Duration { return oldJitter })
	original := waitForWindow(first, time.Time{})
	if original.NextReservationAt.Sub(original.RunAt) != oldInterval-oldJitter {
		t.Fatalf("最初の予約: %+v", original)
	}

	// 24時間枠の13時間目に12時間設定で再起動するケース。
	time.Sleep(time.Until(original.NextReservationAt.Add(-oldInterval + 1300*time.Millisecond)))
	stopFirst()

	var newReservations atomic.Int32
	jitter := func(interval time.Duration) time.Duration {
		if interval != newInterval {
			t.Errorf("新しい実行間隔 = %s", interval)
		}
		newReservations.Add(1)
		return newJitter
	}
	second := newTestBot(t, redisURL, "testbot")
	stopSecond := start(second, newInterval, jitter)

	select {
	case executedAt := <-runs:
		if executedAt.Before(original.RunAt) || !executedAt.Before(original.NextReservationAt) {
			t.Fatalf("予約済みの実行時刻: %s、実際の実行時刻: %s", original.RunAt, executedAt)
		}
	case <-time.After(time.Until(original.NextReservationAt)):
		t.Fatal("再起動前の予約が実行されませんでした")
	}
	completed, err := second.scheduleStore.Load(t.Context(), factMaintenanceSchedule)
	if err != nil {
		t.Fatal(err)
	}
	if !completed.RunAt.IsZero() || !completed.NextReservationAt.Equal(original.NextReservationAt) || newReservations.Load() != 0 {
		t.Fatalf("実行後の予約: %+v、新規予約数: %d", completed, newReservations.Load())
	}
	stopSecond()

	third := newTestBot(t, redisURL, "testbot")
	start(third, newInterval, jitter)
	next := waitForWindow(third, original.NextReservationAt)
	if !next.RunAt.After(original.NextReservationAt) || next.NextReservationAt.Sub(next.RunAt) != newInterval-newJitter || newReservations.Load() != 1 {
		t.Fatalf("次の予約: %+v、新規予約数: %d", next, newReservations.Load())
	}
	select {
	case executedAt := <-runs:
		t.Fatalf("実行済みの予約が再実行されました: %s", executedAt)
	default:
	}
}

func TestWindowedLoopRunsOverdueReservationOnce(t *testing.T) {
	redisURL := "redis://" + miniredis.RunT(t).Addr()
	b := newTestBot(t, redisURL, "testbot")
	now := time.Now()
	window := store.ScheduleWindow{
		RunAt:             now.Add(-2 * time.Hour),
		NextReservationAt: now.Add(-time.Hour),
	}
	if err := b.scheduleStore.Save(t.Context(), autoPostSchedule, window); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runs := make(chan struct{}, 2)
	go b.runInWindowedLoop(ctx, time.Hour, autoPostSchedule, "自動投稿", func(context.Context) {
		runs <- struct{}{}
	}, func(time.Duration) time.Duration { return 30 * time.Minute }, false)

	select {
	case <-runs:
	case <-time.After(time.Second):
		t.Fatal("停止中に時刻を過ぎた予約が実行されませんでした")
	}

	deadline := time.After(time.Second)
	for {
		next, err := b.scheduleStore.Load(t.Context(), autoPostSchedule)
		if err != nil {
			t.Fatal(err)
		}
		if next.NextReservationAt.After(now) {
			if !next.RunAt.After(now) || next.NextReservationAt.Sub(next.RunAt) != 30*time.Minute {
				t.Fatalf("復帰後の予約: %+v", next)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("次回予約が保存されませんでした")
		case <-time.After(5 * time.Millisecond):
		}
	}
	select {
	case <-runs:
		t.Fatal("過去の周期が重複実行されました")
	default:
	}
}
