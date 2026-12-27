package services

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	database "github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/database"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/services/playstore"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

func TestCheckRequestedQuestion(t *testing.T) {
	for _, tc := range []struct {
		topic   string
		chapter int
		ok      bool
	}{
		{"gk_world", 0, true},
		{"gk_world", 3, true},
		{"gk_world", 4, false},
		{"made_up", 0, false},
	} {
		req := &dto.CreateSessionRequestDTO{TopicID: tc.topic, ChapterNo: tc.chapter}
		if err := checkRequestedQuestion(req, "gkw-03-mcq-0001", "gk_world", 3); (err == nil) != tc.ok {
			t.Errorf("topic %q chapter %d: err = %v, want ok=%v", tc.topic, tc.chapter, err, tc.ok)
		}
	}
}

// Codes of a paid subject must not be playable by naming another topic, in any mode.
func TestCreateSession_CodesMustBelongToTopic(t *testing.T) {
	db := testutil.FundedPlayer(t, 611, 0)
	InvalidateTopicPackCache()
	t.Cleanup(InvalidateTopicPackCache)
	if err := db.AutoMigrate(&models.MCQQuestion{}, &models.SortItOutQuestion{}, &models.MatchPair{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS sudden_death_questions AS SELECT * FROM mcq_questions`).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&models.MCQQuestion{QuestionCode: "paid-mcq", TopicID: "paid", ChapterNo: 1, Prompt: "p", OptionA: "a", OptionB: "b", CorrectOption: "a"},
		&models.SortItOutQuestion{QuestionCode: "paid-sort", TopicID: "paid", ChapterNo: 1, PairType: "s1", Prompt: "p", OptionA: "a", OptionB: "b", CorrectOption: "a"},
		&models.MatchPair{ID: "paid-match", TopicID: "paid", ChapterNo: 1, LeftText: "l", RightText: "r"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	t.Cleanup(func() { _ = repo.ClearClientActiveSession(ctx, 611) })
	for mode, code := range map[string]string{
		models.GameModeMCQ: "paid-mcq", models.GameModeSortItOut: "paid-sort", models.GameModeMatchTheFollowing: "paid-match",
	} {
		_, status, err := CreateSession(ctx, 611, &dto.CreateSessionRequestDTO{
			TopicID: "made_up", GameMode: mode, PairType: "s1", QuestionCodes: []string{code}, QuestionCount: 1, AbandonStale: true,
		})
		if status != http.StatusBadRequest || err == nil || !strings.Contains(err.Error(), "does not belong") {
			t.Errorf("%s under a made-up topic: %d %v, want 400", mode, status, err)
		}
	}
	if _, status, err := CreateSession(ctx, 611, &dto.CreateSessionRequestDTO{
		TopicID: "paid", GameMode: models.GameModeMCQ, QuestionCodes: []string{"paid-mcq"}, QuestionCount: 1, AbandonStale: true,
	}); status != http.StatusCreated {
		t.Errorf("own topic: %d %v, want 201", status, err)
	}
}

func cacheTwoQuestionGame(t *testing.T, clientID int, topic string) *models.GameSession {
	t.Helper()
	now := time.Now()
	s := &models.GameSession{ID: uuid.NewString(), ClientID: clientID, TopicID: topic, GameMode: models.GameModeMCQ,
		Status: models.SessionStatusInProgress, TotalQuestions: 2, StartedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := s.SetQuestions([]models.SessionQuestion{
		{QuestionCode: "q1", OptionA: "right", OptionB: "wrong", CorrectOption: "a", CorrectText: "right"},
		{QuestionCode: "q2", OptionA: "right", OptionB: "wrong", CorrectOption: "a", CorrectText: "right"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CacheSession(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.InvalidateCachedSession(context.Background(), s.ID) })
	return s
}

func answers(codes ...string) []dto.SessionAnswerDTO {
	var out []dto.SessionAnswerDTO
	for _, c := range codes {
		out = append(out, dto.SessionAnswerDTO{Question: c, Option: "a", SelectedText: "right", TimeTakenMs: 1000})
	}
	return out
}

// A bad answer in the middle of the list must not lock the good ones.
func TestCompleteSession_RejectedRequestCanBeCorrected(t *testing.T) {
	db := testutil.FundedPlayer(t, 612, 0)
	if err := db.AutoMigrate(&models.MCQQuestion{}); err != nil {
		t.Fatal(err)
	}
	s := cacheTwoQuestionGame(t, 612, "accounts")
	ctx := context.Background()
	if _, status, err := CompleteSession(ctx, 612, &dto.CompleteSessionRequestDTO{Session: s.ID, Answers: answers("q1", "nope")}); err == nil {
		t.Fatalf("unknown question accepted: %d", status)
	}
	if !cache.AcquireAnswerLock(ctx, s.ID, "q1") {
		t.Error("q1 is still locked after the request was refused")
	}
}

// The first finalize fails in PostgreSQL; the retry must award the graded score.
func TestCompleteSession_RetryAfterFailedFinalizeKeepsScore(t *testing.T) {
	url := os.Getenv("MONETIZATION_PG_URL")
	if url == "" {
		t.Skip("set MONETIZATION_PG_URL to a local PostgreSQL to run")
	}
	pg, err := database.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	prev := config.DB
	config.DB = pg
	t.Cleanup(func() {
		config.DB = prev
		if h, err := pg.DB(); err == nil {
			_ = h.Close()
		}
	})
	name := "retry" + uuid.NewString()[:8]
	var id int
	if err := pg.Raw(`INSERT INTO clients (username, email, password) VALUES (?, ?, 'x') RETURNING id`, name, name+"@example.invalid").Scan(&id).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Exec(`DELETE FROM clients WHERE id = ?`, id) })

	ctx := context.Background()
	s := cacheTwoQuestionGame(t, id, strings.Repeat("x", 40)) // too long for topic_id: finalize fails
	req := &dto.CompleteSessionRequestDTO{Session: s.ID, Answers: answers("q1", "q2")}
	if _, status, err := CompleteSession(ctx, id, req); status != http.StatusInternalServerError || err == nil {
		t.Fatalf("first try: %d %v, want 500", status, err)
	}
	saved, err := repo.GetSessionByID(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != models.SessionStatusInProgress {
		t.Fatalf("status after the failure = %q", saved.Status)
	}
	saved.TopicID = "accounts" // the database "recovers"
	if err := repo.UpdateSession(ctx, saved); err != nil {
		t.Fatal(err)
	}
	res, status, err := CompleteSession(ctx, id, req)
	if err != nil || status != http.StatusOK {
		t.Fatalf("retry: %d %v", status, err)
	}
	if res.CorrectCount != 2 || res.FinalScore != 2*MCQCorrectAnswerPoints {
		t.Errorf("retry scored %d correct, %d points; want 2 and %d", res.CorrectCount, res.FinalScore, 2*MCQCorrectAnswerPoints)
	}
}

func TestLoadTopicPacks_TimeLimit(t *testing.T) {
	f := newBillingFixture(t, false)
	InvalidateTopicPackCache()
	t.Cleanup(InvalidateTopicPackCache)
	var left time.Duration
	see := func(tx *gorm.DB) {
		if d, ok := tx.Statement.Context.Deadline(); ok {
			left = time.Until(d)
		}
	}
	_ = f.db.Callback().Query().Before("*").Register("test:deadline", see)
	_ = f.db.Callback().Row().Before("*").Register("test:deadline", see)

	if _, err := loadTopicPacks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left < 5*time.Second {
		t.Errorf("first load had %v, want about 8s: nothing to fall back on", left)
	}
	topicPackMu.Lock()
	topicPackLoaded = time.Now().Add(-2 * topicPackCacheTTL)
	topicPackMu.Unlock()
	if _, err := loadTopicPacks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left > 2*time.Second {
		t.Errorf("refresh had %v, want at most 2s: a stale copy exists", left)
	}
}

// voidedDown is a Google Play whose voided-purchases list fails.
type voidedDown struct{ *fakePlay }

func (voidedDown) ListVoided(context.Context, time.Time) ([]playstore.VoidedPurchase, error) {
	return nil, errors.New("google 503")
}

func TestBillingSweepLock(t *testing.T) {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		t.Skip("set REDIS_ADDR to a local Redis to run")
	}
	f := newBillingFixture(t, false)
	rdb := redis.NewClient(&redis.Options{Addr: addr, DB: 14})
	prev := config.RedisClient
	config.RedisClient = rdb
	ctx := context.Background()
	t.Cleanup(func() {
		rdb.Del(ctx, billingSweepLock)
		config.RedisClient = prev
		_ = rdb.Close()
	})
	rdb.Del(ctx, billingSweepLock)

	restore := SetBillingForTest(voidedDown{f.play}, testBillingSecret, false)
	if wait := sweepIfDue(ctx, time.Hour); wait != billingSweepLease {
		t.Errorf("after a failed sweep wait = %v, want %v", wait, billingSweepLease)
	}
	if n := rdb.Exists(ctx, billingSweepLock).Val(); n != 0 {
		t.Error("a failed sweep kept the lock")
	}
	restore()

	if wait := sweepIfDue(ctx, time.Hour); wait != time.Hour {
		t.Errorf("after a complete sweep wait = %v, want 1h", wait)
	}
	if ttl := rdb.TTL(ctx, billingSweepLock).Val(); ttl < 50*time.Minute || ttl > 54*time.Minute {
		t.Errorf("lock ttl after a complete sweep = %v, want about 54m", ttl)
	}
	if wait := sweepIfDue(ctx, time.Hour); wait != billingSweepLease {
		t.Errorf("when another instance holds the lock wait = %v, want %v", wait, billingSweepLease)
	}

	// Not configured: the lock stays free for instances that can sweep.
	rdb.Del(ctx, billingSweepLock)
	billingMu.Lock()
	rt, cfg := billingRT, config.AppConfig
	billingRT, config.AppConfig = nil, nil
	billingMu.Unlock()
	sweepIfDue(ctx, time.Hour)
	billingMu.Lock()
	billingRT, config.AppConfig = rt, cfg
	billingMu.Unlock()
	if n := rdb.Exists(ctx, billingSweepLock).Val(); n != 0 {
		t.Error("an instance without billing took the lock")
	}
}
