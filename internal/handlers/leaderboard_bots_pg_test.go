package handlers_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/services"
)

// The in-memory tests in services cannot check the ranking SQL, so this runs it
// on PostgreSQL (skipped when the test database is unreachable). It only reads.
func TestLeaderboardBots_PostgreSQL(t *testing.T) {
	setupTestApp(t)
	prev := config.AppConfig.Leaderboard
	t.Cleanup(func() { config.AppConfig.Leaderboard = prev })
	ctx := context.Background()
	const player = 1

	// list reads the whole board 10 at a time, checks the pages form one ranking,
	// and returns how many real players and bots are on it.
	list := func(filter dto.LeaderboardFilterDTO) (players, bots int) {
		t.Helper()
		var items []dto.LeaderboardItemDTO
		res := &dto.LeaderboardResponseDTO{HasMore: true}
		for filter.Page, filter.PageSize = 1, 10; res.HasMore; filter.Page++ {
			var err error
			if res, _, err = services.GetLeaderboard(ctx, player, &filter); err != nil {
				t.Fatalf("%+v: %v", filter, err)
			}
			items = append(items, res.Items...)
		}
		if int(res.TotalCount) != len(items) {
			t.Errorf("%+v: total_count = %d, but the pages list %d", filter, res.TotalCount, len(items))
		}
		seen := map[string]bool{}
		for i, item := range items {
			if item.Rank != i+1 || seen[item.UserID] || (i > 0 && item.Score > items[i-1].Score) {
				t.Errorf("%+v: place %d is out of order or repeated: %+v", filter, i+1, item)
			}
			seen[item.UserID] = true
			if item.IsCurrentUser && (res.CurrentUserRank == nil || *res.CurrentUserRank != item.Rank) {
				t.Errorf("%+v: current_user_rank = %v, want %d", filter, res.CurrentUserRank, item.Rank)
			}
			if strings.HasPrefix(item.UserID, "bot-") {
				bots++
			} else {
				players++
			}
		}
		return players, bots
	}

	config.AppConfig.Leaderboard.BotsEnabled = false
	realPlayers, bots := list(dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly})
	if realPlayers == 0 || bots != 0 {
		t.Fatalf("with bots off: %d players and %d bots", realPlayers, bots)
	}

	config.AppConfig.Leaderboard.BotsEnabled = true
	for _, tt := range []struct {
		filter  dto.LeaderboardFilterDTO
		minBots int
	}{
		{dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeDaily}, 0}, // empty early in the day
		{dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeWeekly}, 20},
		{dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly}, 25},
		{dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeAllTime}, 25},
		{dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly, GameMode: models.GameModeMCQ, SubjectID: "accounts12"}, 5},
	} {
		if players, bots := list(tt.filter); players != realPlayers || bots < tt.minBots {
			t.Errorf("%+v: %d players and %d bots, want %d players and at least %d bots", tt.filter, players, bots, realPlayers, tt.minBots)
		}
	}

	// On equal points real players come first, even if the bot played last.
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	res, err := repo.GetLeaderboard(ctx, &dto.LeaderboardFilterDTO{
		TimeRange: dto.TimeRangeDaily, SubjectID: "no-such-subject", Page: 1, PageSize: 100,
	}, player, []repo.LeaderboardBot{{ClientID: -1, UserID: "bot-01", DisplayName: "A bot", AvatarID: "owl", LatestActivity: tomorrow}})
	if err != nil {
		t.Fatal(err)
	}
	if last := res.Items[len(res.Items)-1]; last.UserID != "bot-01" || last.AvatarID != "owl" || last.AvatarURL != nil {
		t.Errorf("last place = %+v, want the bot, because everyone has 0 points", last)
	}
}
