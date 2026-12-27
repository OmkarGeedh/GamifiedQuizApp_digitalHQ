package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	db "github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/database"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// These need PostgreSQL (window functions, row locks, deadlocks). They are opt-in,
// like TestMonetization_PostgreSQL: MONETIZATION_PG_URL=<local db> go test ./internal/repo
func openPG(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("MONETIZATION_PG_URL")
	if url == "" {
		t.Skip("set MONETIZATION_PG_URL to a local PostgreSQL to run")
	}
	pg, err := db.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	prev := config.DB
	config.DB = pg
	cache.ClearLocalSnapshots()
	t.Cleanup(func() {
		config.DB = prev
		cache.ClearLocalSnapshots()
		if s, err := pg.DB(); err == nil {
			_ = s.Close()
		}
	})
	return pg
}

func pgPlayer(t *testing.T, pg *gorm.DB, name string) int {
	t.Helper()
	name = fmt.Sprintf("%s%d", name, time.Now().UnixNano())
	var id int
	if err := pg.Raw(`INSERT INTO clients (username, email, password) VALUES (?, ?, 'x') RETURNING id`, name, name+"@example.invalid").Scan(&id).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Exec(`DELETE FROM clients WHERE id = ?`, id) })
	return id
}

func pgGame(t *testing.T, pg *gorm.DB, clientID, score int, at time.Time) {
	t.Helper()
	if err := pg.Exec(`INSERT INTO leaderboard_game_results (session_id, client_id, topic_id, game_mode, final_score, completed_at)
		VALUES (?, ?, 'accounts', 'mcq', ?, ?)`, uuid.NewString(), clientID, score, at).Error; err != nil {
		t.Fatal(err)
	}
}

func TestLeaderboard_PostgreSQL_RankOffPage(t *testing.T) {
	pg, ctx, now := openPG(t), context.Background(), time.Now().UTC()
	top, tiedA, tiedB, idle := pgPlayer(t, pg, "top"), pgPlayer(t, pg, "tieda"), pgPlayer(t, pg, "tiedb"), pgPlayer(t, pg, "idle")
	pgGame(t, pg, top, 1_000_000, now.Add(-time.Hour))
	pgGame(t, pg, tiedA, 900_000, now.Add(-time.Hour))
	pgGame(t, pg, tiedB, 900_000, now.Add(-2*time.Hour))
	pgGame(t, pg, idle, 5_000_000, now.AddDate(0, 0, -8)) // outside the week
	bots := []LeaderboardBot{{ClientID: -1, UserID: "bot-01", DisplayName: "Bot", Score: 950_000, LatestActivity: now}}
	filter := &dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeWeekly, Page: 1, PageSize: 2}

	get := func(me int) *dto.LeaderboardResponseDTO {
		t.Helper()
		res, err := GetLeaderboard(ctx, filter, me, bots)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := get(top)
	if *res.CurrentUserRank != 1 || !res.Items[0].IsCurrentUser || res.Items[1].UserID != "bot-01" || !res.HasMore {
		t.Fatalf("top: %+v", res)
	}
	// The shared page must not carry another player's marker.
	if res := get(tiedA); *res.CurrentUserRank != 3 || res.Items[0].IsCurrentUser {
		t.Fatalf("tiedA rank %d, items %+v", *res.CurrentUserRank, res.Items)
	}
	if res := get(tiedB); *res.CurrentUserRank != 3 {
		t.Fatalf("tiedB rank %d, want the shared 3", *res.CurrentUserRank)
	}
	// weekly = last 7 days, not a running total; bots are not counted here.
	if score, _, err := WeeklyStanding(ctx, idle); err != nil || score != 0 {
		t.Fatalf("idle weekly score = %d, %v; want 0", score, err)
	}
	if score, rank, err := WeeklyStanding(ctx, tiedB); err != nil || score != 900_000 || rank != 2 {
		t.Fatalf("tiedB standing = %d, %d, %v", score, rank, err)
	}
}

func TestWalletLedger_PostgreSQL_CursorPages(t *testing.T) {
	pg, ctx := openPG(t), context.Background()
	me := pgPlayer(t, pg, "ledger")
	at := time.Now().UTC().Truncate(time.Microsecond)
	for range 5 { // same timestamp: only the id separates them
		if err := pg.Exec(`INSERT INTO wallet_ledger (client_id, transaction_type, amount, currency, created_at) VALUES (?, 'quiz_reward', 1, 'coins', ?)`, me, at).Error; err != nil {
			t.Fatal(err)
		}
	}
	page, total, err := GetWalletLedgerHistory(ctx, me, 2, 0)
	if err != nil || total != 5 {
		t.Fatalf("total=%d %v", total, err)
	}
	seen := map[string]bool{}
	for len(page) > 0 {
		for _, e := range page {
			if seen[e.ID] {
				t.Fatalf("%s returned twice", e.ID)
			}
			seen[e.ID] = true
		}
		last := page[len(page)-1]
		if page, err = GetWalletLedgerBefore(ctx, me, 2, last.CreatedAt, last.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 5 {
		t.Fatalf("saw %d of 5 entries", len(seen))
	}
}

func TestInTx_PostgreSQL_RetriesDeadlock(t *testing.T) {
	pg, ctx := openPG(t), context.Background()
	a, b := pgPlayer(t, pg, "dla"), pgPlayer(t, pg, "dlb")
	var meet sync.WaitGroup
	meet.Add(2)
	lock := func(first, second int) error {
		attempts := 0
		return inTx(ctx, func(tx *gorm.DB) error {
			attempts++
			if err := tx.Exec(`UPDATE clients SET coins = coins + 1 WHERE id = ?`, first).Error; err != nil {
				return err
			}
			if attempts == 1 { // both hold their first row before asking for the other
				meet.Done()
				meet.Wait()
			}
			return tx.Exec(`UPDATE clients SET coins = coins + 1 WHERE id = ?`, second).Error
		})
	}
	errs := make(chan error, 2)
	go func() { errs <- lock(a, b) }()
	go func() { errs <- lock(b, a) }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("deadlock was not retried: %v", err)
		}
	}
	var coins []int
	pg.Raw(`SELECT coins FROM clients WHERE id IN (?, ?)`, a, b).Scan(&coins)
	if len(coins) != 2 || coins[0] != 102 || coins[1] != 102 {
		t.Fatalf("coins = %v, want 102 each (applied exactly once per transaction)", coins)
	}
}

func TestInTx_DoesNotRetryBusinessErrors(t *testing.T) {
	openPG(t)
	calls := 0
	err := inTx(context.Background(), func(*gorm.DB) error { calls++; return ErrInsufficientFunds })
	if !errors.Is(err, ErrInsufficientFunds) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
