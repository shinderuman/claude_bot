package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func TestScheduleStoreSeparatesBotAndTask(t *testing.T) {
	redis := miniredis.RunT(t)
	newStore := func(username string) *ScheduleStore {
		t.Helper()
		s, err := NewScheduleStore("redis://"+redis.Addr(), username)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	first, second := newStore("first"), newStore("second")
	now := time.Now().UTC()
	maintenance := ScheduleWindow{RunAt: now.Add(time.Hour), NextReservationAt: now.Add(24 * time.Hour)}
	post := ScheduleWindow{RunAt: now.Add(time.Minute), NextReservationAt: now.Add(time.Hour)}

	for _, tc := range []struct {
		store *ScheduleStore
		task  string
		want  ScheduleWindow
	}{
		{first, "fact_maintenance", maintenance},
		{first, "auto_post", post},
		{second, "fact_maintenance", post},
	} {
		if err := tc.store.Save(t.Context(), tc.task, tc.want); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		store *ScheduleStore
		task  string
		want  ScheduleWindow
	}{
		{newStore("first"), "fact_maintenance", maintenance},
		{first, "auto_post", post},
		{second, "fact_maintenance", post},
		{second, "auto_post", ScheduleWindow{}},
	} {
		got, err := tc.store.Load(t.Context(), tc.task)
		if err != nil || !got.RunAt.Equal(tc.want.RunAt) || !got.NextReservationAt.Equal(tc.want.NextReservationAt) {
			t.Fatalf("schedule = %+v, %v, want %+v", got, err, tc.want)
		}
	}

	maintenance.RunAt = time.Time{}
	if err := first.Save(t.Context(), "fact_maintenance", maintenance); err != nil {
		t.Fatal(err)
	}
	data, err := redis.Get(scheduleKeyPrefix + "first:fact_maintenance")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields["next_reservation_at"] == nil {
		t.Fatalf("completed reservation = %s", data)
	}
}
