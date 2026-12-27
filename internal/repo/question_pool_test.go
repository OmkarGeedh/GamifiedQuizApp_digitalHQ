package repo

import (
	"context"
	"testing"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
)

// Re-seeding can replace every code; the pooled codes then point at nothing.
func TestSortPool_ReloadsAfterReseed(t *testing.T) {
	db := testutil.NewDB(t)
	cache.ClearLocalSnapshots()
	t.Cleanup(cache.ClearLocalSnapshots)
	if err := db.AutoMigrate(&models.SortItOutQuestion{}); err != nil {
		t.Fatal(err)
	}
	seed := func(codes ...string) {
		db.Exec(`DELETE FROM sort_it_out_questions`)
		for _, c := range codes {
			if err := db.Create(&models.SortItOutQuestion{QuestionCode: c, TopicID: "reseed", ChapterNo: 1, PairType: "s1"}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx := context.Background()
	for _, codes := range [][]string{{"old1", "old2"}, {"new1", "new2", "new3"}} {
		seed(codes...)
		got, err := GetSortItOutQuestions(ctx, "reseed", 1, "s1", 10)
		if err != nil || len(got) != len(codes) {
			t.Fatalf("after seeding %v got %d questions, %v", codes, len(got), err)
		}
	}
}
