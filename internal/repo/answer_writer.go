package repo

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
)

var (
	// answerWriteSlots caps how many connections background history writes use, so
	// a burst of answers cannot starve player requests. Keep it well below
	// DB_MAX_OPEN_CONNS.
	answerWriteSlots    = make(chan struct{}, 4)
	pendingAnswerWrites atomic.Int64
)

// RecordAnswerAsync stores answer history without making the player wait.
func RecordAnswerAsync(rec *models.UserQuestionHistory) {
	pendingAnswerWrites.Add(1)
	go func() {
		defer pendingAnswerWrites.Add(-1)
		answerWriteSlots <- struct{}{}
		defer func() { <-answerWriteSlots }()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := RecordAnswer(ctx, rec); err != nil {
			log.Printf("answer history not stored for %s: %v", rec.QuestionCode, err)
		}
	}()
}

// DrainAnswerWrites waits until every queued answer is stored or ctx ends, and
// returns how many were left. Call it on shutdown, before closing the pool.
func DrainAnswerWrites(ctx context.Context) int64 {
	for {
		left := pendingAnswerWrites.Load()
		if left == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return left
		case <-time.After(20 * time.Millisecond):
		}
	}
}
