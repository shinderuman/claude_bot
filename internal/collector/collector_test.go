package collector

import (
	"context"
	"sync"
	"testing"
	"time"

	"claude_bot/internal/config"
	"claude_bot/internal/discovery"
	"claude_bot/internal/mastodon"

	gomastodon "github.com/mattn/go-mastodon"
)

func TestCleanupExpiredSets(t *testing.T) {
	cfg := &config.Config{}

	fc := &FactCollector{
		config:           cfg,
		processedURLs:    sync.Map{},
		fediverseDomains: sync.Map{},
	}

	now := time.Now()
	expiredTime := now.Add(-CacheTTL - time.Hour)
	validTime := now.Add(-time.Minute)

	fc.processedURLs.Store("expired_url", expiredTime)
	fc.processedURLs.Store("valid_url", validTime)

	fc.fediverseDomains.Store("expired.com", expiredTime)
	fc.fediverseDomains.Store("valid.com", validTime)

	fc.cleanupExpiredSets(now)

	if _, ok := fc.processedURLs.Load("expired_url"); ok {
		t.Error("Expired URL should be removed")
	}
	if _, ok := fc.processedURLs.Load("valid_url"); !ok {
		t.Error("Valid URL should be kept")
	}

	if _, ok := fc.fediverseDomains.Load("expired.com"); ok {
		t.Error("Expired domain should be removed")
	}
	if _, ok := fc.fediverseDomains.Load("valid.com"); !ok {
		t.Error("Valid domain should be kept")
	}
}

func TestReserveHourlyProcessingSlotReleasesExpiredCapacity(t *testing.T) {
	collector := NewFactCollector(&config.Config{FactCollectionMaxPerHour: 2}, nil, nil)
	collector.processedTimes = []time.Time{time.Now().Add(-2 * time.Hour), time.Now().Add(-time.Minute)}

	if !collector.reserveHourlyProcessingSlot() {
		t.Fatal("expired processing slot still counted against the quota")
	}
	if collector.reserveHourlyProcessingSlot() {
		t.Fatal("collector exceeded the hourly quota")
	}
}

func TestChatGPTPlanQueuesHomeEventsFromPeers(t *testing.T) {
	key, err := discovery.GetPeerAuthKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		LLMProvider: config.LLMProviderOpenAI, FactCollectionHome: true, FactCollectionEnabled: true,
		FactCollectionMaxPerHour: 2, URLBlacklist: &config.URLBlacklist{},
	}
	collector := NewFactCollector(cfg, nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	status := &gomastodon.Status{
		Visibility: "public", Content: "観測の記録",
		Account: gomastodon.Account{
			Acct: "peer@remote.test", Username: "peer",
			Fields: []gomastodon.Field{{Name: mastodon.ProfileFieldSystemID, Value: key}},
		},
	}
	collector.ProcessHomeEvent(ctx, &gomastodon.UpdateEvent{Status: status})
	if len(collector.processedTimes) != 1 {
		t.Fatal("rejected the remote peer before regular collection processing")
	}
	local := *status
	local.Account.Acct = local.Account.Username
	collector.ProcessHomeEvent(ctx, &gomastodon.UpdateEvent{Status: &local})
	if len(collector.processedTimes) != 2 {
		t.Fatal("rejected the local peer before regular collection processing")
	}
}
