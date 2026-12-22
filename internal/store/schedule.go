package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const scheduleKeyPrefix = "claude_bot:schedule:"

type ScheduleWindow struct {
	RunAt             time.Time `json:"run_at,omitzero"`
	NextReservationAt time.Time `json:"next_reservation_at"`
}

type ScheduleStore struct {
	client *redis.Client
	prefix string
}

func NewScheduleStore(url, username string) (*ScheduleStore, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	return &ScheduleStore{
		client: redis.NewClient(opts),
		prefix: scheduleKeyPrefix + username + ":",
	}, nil
}

func (s *ScheduleStore) Load(ctx context.Context, task string) (ScheduleWindow, error) {
	var window ScheduleWindow
	data, err := s.client.Get(ctx, s.prefix+task).Bytes()
	if errors.Is(err, redis.Nil) {
		return window, nil
	}
	if err != nil {
		return window, err
	}
	if err := json.Unmarshal(data, &window); err != nil {
		return window, err
	}
	if window.NextReservationAt.IsZero() || (!window.RunAt.IsZero() && !window.RunAt.Before(window.NextReservationAt)) {
		return window, errors.New("周期予約の時刻が不正です")
	}
	return window, nil
}

func (s *ScheduleStore) Save(ctx context.Context, task string, window ScheduleWindow) error {
	data, err := json.Marshal(window)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, s.prefix+task, data, 0).Err()
}

func (s *ScheduleStore) Close() error {
	return s.client.Close()
}
