package repo

import (
	"context"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
)

// Without Redis nothing expires by itself, so the sweeper must free old sessions,
// their active-game pointers and answer locks, and leave current games alone.
func TestAbandonInactiveSessions_FreesOldMemory(t *testing.T) {
	orig := config.RedisClient
	config.RedisClient = nil
	defer func() { config.RedisClient = orig }()

	ctx := context.Background()
	const ttl = 5 * time.Minute
	start := func(id string, clientID int) {
		if err := CacheSession(ctx, &models.GameSession{ID: id, ClientID: clientID}); err != nil {
			t.Fatal(err)
		}
		if err := SetClientActiveSession(ctx, clientID, id, models.GameModeMCQ); err != nil {
			t.Fatal(err)
		}
	}
	start("sweep-old", 9001)
	start("sweep-live", 9002) // a slow game: saved at its start and not since
	defer InvalidateCachedSession(ctx, "sweep-live")
	defer ClearClientActiveSession(ctx, 9002)

	savedAgo := func(id string, ago time.Duration) {
		entry, _ := memSessionStore.Load(id)
		memSessionStore.Store(id, &memSession{session: entry.(*memSession).session, savedAt: time.Now().Add(-ago)})
	}
	savedAgo("sweep-old", ttl+time.Minute)
	savedAgo("sweep-live", ttl-time.Minute)

	if n, err := AbandonInactiveSessions(ctx, ttl); err != nil || n != 1 {
		t.Fatalf("freed %d sessions (err %v), want 1", n, err)
	}
	if _, ok := GetCachedSession(ctx, "sweep-old"); ok {
		t.Error("old session is still in memory")
	}
	if _, ok := GetClientActiveSession(ctx, 9001); ok {
		t.Error("pointer to the old session is still in memory")
	}
	if _, ok := GetCachedSession(ctx, "sweep-live"); !ok {
		t.Error("current session was removed")
	}
	if _, ok := GetClientActiveSession(ctx, 9002); !ok {
		t.Error("pointer to the current session was removed")
	}
}

func TestSweepAnswerLocks(t *testing.T) {
	orig := config.RedisClient
	config.RedisClient = nil
	defer func() { config.RedisClient = orig }()

	ctx := context.Background()
	if !cache.AcquireAnswerLock(ctx, "sweep-locks", "q1") {
		t.Fatal("first lock refused")
	}
	cache.SweepAnswerLocks(time.Now().Add(-time.Minute))
	if cache.AcquireAnswerLock(ctx, "sweep-locks", "q1") {
		t.Error("a recent lock was removed")
	}
	cache.SweepAnswerLocks(time.Now().Add(time.Minute))
	if !cache.AcquireAnswerLock(ctx, "sweep-locks", "q1") {
		t.Error("an old lock is still held")
	}
}
