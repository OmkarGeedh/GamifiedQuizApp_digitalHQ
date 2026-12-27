package services

import (
	"context"
	"testing"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
)

// A profile edit that read the row before a wallet credit must not undo the credit.
func TestProfileSaveKeepsConcurrentCredit(t *testing.T) {
	db := testutil.NewDB(t)
	ctx := context.Background()
	id := testutil.SeedClient(t, db, "lostupdate")
	stale, err := repo.GetProfileByClientID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	before := stale.Coins
	if err := db.Exec("UPDATE clients SET coins = coins + 50 WHERE id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	stale.AvatarID = "fox"
	if err := repo.SaveProfileWithDisplayName(ctx, stale, nil); err != nil {
		t.Fatal(err)
	}
	var got models.Profile
	db.First(&got, "id = ?", id)
	if got.Coins != before+50 || got.AvatarID != "fox" {
		t.Fatalf("coins=%d want %d, avatar=%q", got.Coins, before+50, got.AvatarID)
	}
}
