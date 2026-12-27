package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnapshot_LoadsOnceThenExpires(t *testing.T) {
	ClearLocalSnapshots()
	var loads atomic.Int32
	load := func(context.Context) (int, error) {
		time.Sleep(20 * time.Millisecond)
		return int(loads.Add(1)), nil
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := Snapshot(context.Background(), "test:once", 200*time.Millisecond, load); err != nil || v != 1 {
				t.Errorf("got %d, %v; want 1", v, err)
			}
		}()
	}
	wg.Wait()
	time.Sleep(220 * time.Millisecond)
	if v, _ := Snapshot(context.Background(), "test:once", 200*time.Millisecond, load); v != 2 {
		t.Fatalf("after ttl got %d, want a fresh load", v)
	}
}

func TestSnapshot_ErrorsAreNotCached(t *testing.T) {
	ClearLocalSnapshots()
	fail := errors.New("down")
	if _, err := Snapshot(context.Background(), "test:err", time.Minute, func(context.Context) (int, error) { return 0, fail }); !errors.Is(err, fail) {
		t.Fatalf("err = %v", err)
	}
	if v, err := Snapshot(context.Background(), "test:err", time.Minute, func(context.Context) (int, error) { return 7, nil }); err != nil || v != 7 {
		t.Fatalf("got %d, %v", v, err)
	}
}
