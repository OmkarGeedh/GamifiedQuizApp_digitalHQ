package cache

import (
	"context"
	"sync"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
)

type snapshot struct {
	At    time.Time
	Value any
}

var (
	snapshotMu sync.Mutex
	snapshots  = map[string]snapshot{}
)

const (
	maxLocalSnapshots   = 200 // keys contain request filters, so bound the memory
	snapshotLoadTimeout = 8 * time.Second
)

// Snapshot returns a value shared by all players that may be up to ttl old. It
// looks in this process, then Redis, then calls load once however many requests
// are waiting. The returned value is shared: callers must not change it.
func Snapshot[T any](ctx context.Context, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	if v, ok := localSnapshot[T](key, ttl); ok {
		return v, nil
	}
	v, err, _ := RequestGroup.Do("snapshot:"+key, func() (any, error) {
		if v, ok := localSnapshot[T](key, ttl); ok {
			return v, nil
		}
		// One caller leaving must not fail the others waiting for this load.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotLoadTimeout)
		defer cancel()

		// At travels with the value, so the two layers never add up to 2x ttl.
		var shared struct {
			At    time.Time
			Value T
		}
		if !GetJSON(lctx, key, &shared) || time.Since(shared.At) >= ttl {
			value, err := load(lctx)
			if err != nil {
				return nil, err
			}
			shared.At, shared.Value = time.Now(), value
			_ = SetJSON(lctx, key, shared, ttl)
		}
		snapshotMu.Lock()
		if len(snapshots) >= maxLocalSnapshots {
			clear(snapshots)
		}
		snapshots[key] = snapshot{At: shared.At, Value: shared.Value}
		snapshotMu.Unlock()
		return shared.Value, nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

func localSnapshot[T any](key string, ttl time.Duration) (T, bool) {
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	if s, ok := snapshots[key]; ok && time.Since(s.At) < ttl {
		v, ok := s.Value.(T)
		return v, ok
	}
	var zero T
	return zero, false
}

// DropSnapshot removes one snapshot from this process and Redis, so the next
// Snapshot call loads it again. Use it when the value turns out to be outdated.
func DropSnapshot(ctx context.Context, key string) {
	snapshotMu.Lock()
	delete(snapshots, key)
	snapshotMu.Unlock()
	_ = Delete(ctx, key)
}

// ClearLocalSnapshots empties this process's snapshots (tests).
func ClearLocalSnapshots() {
	snapshotMu.Lock()
	clear(snapshots)
	snapshotMu.Unlock()
}

// TryLock takes a lock shared by all instances until ttl passes. Without Redis,
// or when Redis fails, it reports true: the caller must be safe to run twice.
func TryLock(ctx context.Context, key string, ttl time.Duration) bool {
	if !IsRedisAvailable() {
		return true
	}
	ok, err := config.RedisClient.SetNX(ctx, key, "1", ttl).Result()
	return err != nil || ok
}

// HoldLock keeps a lock taken with TryLock for ttl from now.
func HoldLock(ctx context.Context, key string, ttl time.Duration) {
	if IsRedisAvailable() {
		_ = config.RedisClient.Set(ctx, key, "1", ttl).Err()
	}
}
