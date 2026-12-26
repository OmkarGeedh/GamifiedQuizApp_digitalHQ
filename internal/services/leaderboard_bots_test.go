package services

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
)

// A fixed evening (11:30 PM in India) after every bot has finished for the day.
var botTestNow = time.Date(2027, 1, 20, 18, 0, 0, 0, time.UTC)

func setLeaderboardBots(t *testing.T, enabled bool) {
	t.Helper()
	prev := config.AppConfig
	config.AppConfig = &config.Config{Leaderboard: config.LeaderboardConfig{BotsEnabled: enabled}}
	t.Cleanup(func() { config.AppConfig = prev })
}

// botScores returns each scoring bot's points by name.
func botScores(filter dto.LeaderboardFilterDTO, now time.Time) map[string]int {
	scores := map[string]int{}
	for _, b := range leaderboardBots(&filter, now) {
		scores[b.DisplayName] = b.Score
	}
	return scores
}

func TestLeaderboardBots_Roster(t *testing.T) {
	if len(leaderboardBotRoster) != 25 {
		t.Errorf("roster has %d bots, want 25", len(leaderboardBotRoster))
	}
	names := map[string]bool{}
	for _, bot := range leaderboardBotRoster {
		if names[bot.name] {
			t.Errorf("%s is listed twice", bot.name)
		}
		names[bot.name] = true
		if len(botSubjects[bot.grade]) == 0 {
			t.Errorf("%s: grade %d has no subjects", bot.name, bot.grade)
		}
	}
}

func TestLeaderboardBots_SameDayGivesTheSameGames(t *testing.T) {
	day := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	differs := false
	for _, bot := range leaderboardBotRoster {
		for d := range 30 {
			today := day.AddDate(0, 0, d)
			games := botGamesOn(bot, today)
			if !reflect.DeepEqual(games, botGamesOn(bot, today)) {
				t.Fatalf("%s: games on %s changed between calls", bot.name, today.Format(time.DateOnly))
			}
			differs = differs || !reflect.DeepEqual(games, botGamesOn(bot, today.AddDate(0, 0, 1)))
			for _, g := range games {
				if g.finishedAt.Before(today) || !g.finishedAt.Before(today.AddDate(0, 0, 1)) {
					t.Fatalf("%s: game on %s finished at %s", bot.name, today.Format(time.DateOnly), g.finishedAt)
				}
			}
		}
	}
	if !differs {
		t.Error("every day has the same games")
	}
}

// During a day the daily board starts empty and only grows, as games finish.
func TestLeaderboardBots_DailyScoresGrowThroughTheDay(t *testing.T) {
	setLeaderboardBots(t, true)
	daily := dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeDaily}
	midnight := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)

	if got := botScores(daily, midnight); len(got) != 0 {
		t.Errorf("at midnight the daily board has %d bots, want none", len(got))
	}
	previous := map[string]int{}
	for now := midnight; now.Before(midnight.AddDate(0, 0, 1)); now = now.Add(30 * time.Minute) {
		for _, b := range leaderboardBots(&daily, now) {
			if b.LatestActivity.After(now) {
				t.Fatalf("at %s %s already has a game finished at %s", now, b.DisplayName, b.LatestActivity)
			}
		}
		scores := botScores(daily, now)
		for name, before := range previous {
			if scores[name] < before {
				t.Fatalf("at %s %s dropped from %d to %d", now, name, before, scores[name])
			}
		}
		previous = scores
	}
	if len(previous) == 0 {
		t.Error("no bot scored all day")
	}
}

func TestLeaderboardBots_WeeklyScoresGoUpAndDown(t *testing.T) {
	setLeaderboardBots(t, true)
	weekly := dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeWeekly}

	const days = 60
	up, down := map[string]int{}, map[string]int{}
	before := botScores(weekly, botTestNow)
	for d := 1; d <= days; d++ {
		after := botScores(weekly, botTestNow.AddDate(0, 0, d))
		for _, bot := range leaderboardBotRoster {
			if after[bot.name] > before[bot.name] {
				up[bot.name]++
			} else if after[bot.name] < before[bot.name] {
				down[bot.name]++
			}
		}
		before = after
	}
	for _, bot := range leaderboardBotRoster {
		if up[bot.name] < days/10 || down[bot.name] < days/10 {
			t.Errorf("%s went up on %d and down on %d of %d days", bot.name, up[bot.name], down[bot.name], days)
		}
	}
}

func TestLeaderboardBots_FiltersAddUpToTheTotal(t *testing.T) {
	setLeaderboardBots(t, true)
	total := botScores(dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly}, botTestNow)

	byMode := map[string]int{}
	for _, mode := range []string{models.GameModeMCQ, models.GameModeSuddenDeath, models.GameModeSortItOut, models.GameModeMatchTheFollowing} {
		scores := botScores(dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly, GameMode: mode}, botTestNow)
		if len(scores) == 0 {
			t.Errorf("no bot scored in %s", mode)
		}
		for name, score := range scores {
			byMode[name] += score
		}
	}
	bySubject := map[string]int{}
	for _, subjects := range botSubjects {
		for _, subject := range subjects {
			for name, score := range botScores(dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly, SubjectID: subject.id}, botTestNow) {
				bySubject[name] += score
			}
		}
	}
	if !reflect.DeepEqual(byMode, total) {
		t.Errorf("scores by game = %v, want %v", byMode, total)
	}
	if !reflect.DeepEqual(bySubject, total) {
		t.Errorf("scores by subject = %v, want %v", bySubject, total)
	}

	noContent := dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly, SubjectID: "maths1", GameMode: models.GameModeMatchTheFollowing}
	if got := botScores(noContent, botTestNow); len(got) != 0 {
		t.Errorf("bots scored in 11th Maths Match, which has no questions: %v", got)
	}
}

// "All Time" is the last 30 days for a bot, so real players can overtake for good.
func TestLeaderboardBots_AllTimeIsTheLast30Days(t *testing.T) {
	setLeaderboardBots(t, true)
	allTime := leaderboardBots(&dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeAllTime}, botTestNow)
	monthly := leaderboardBots(&dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeMonthly}, botTestNow)
	if len(allTime) == 0 || !reflect.DeepEqual(allTime, monthly) {
		t.Errorf("all time = %v, want the monthly rows %v", allTime, monthly)
	}
}

// Medium difficulty: about 2,600 points a week for the top bot and 740 for the
// middle one. This fails if a change to the levels or the scoring rules makes the
// bots much easier or harder.
func TestLeaderboardBots_MediumDifficulty(t *testing.T) {
	setLeaderboardBots(t, true)
	const weeks = 40
	top, middle := 0, 0
	for w := range weeks {
		scores := make([]int, len(leaderboardBotRoster)) // bots without points stay 0
		for i, b := range leaderboardBots(&dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeWeekly}, botTestNow.AddDate(0, 0, 7*w)) {
			scores[i] = b.Score
		}
		slices.Sort(scores)
		top += scores[len(scores)-1]
		middle += scores[len(scores)/2]
	}
	top, middle = top/weeks, middle/weeks
	t.Logf("average weekly score: top bot %d, middle bot %d", top, middle)
	if top < 2200 || top > 3000 {
		t.Errorf("top bot averages %d points a week, want about 2,600", top)
	}
	if middle < 600 || middle > 950 {
		t.Errorf("middle bot averages %d points a week, want about 740", middle)
	}
}

func seedLeaderboardPlayer(id int, name string, score int) {
	repo.SeedInMemoryClient(&models.Client{ID: id, Username: name, Status: "active"})
	if score > 0 {
		_ = repo.RecordInMemoryLeaderboardResult(&models.LeaderboardGameResult{
			SessionID: name, ClientID: id, TopicID: "accounts", GameMode: models.GameModeMCQ,
			FinalScore: score, CompletedAt: time.Now().UTC().Add(-time.Hour),
		})
	}
}

func TestLeaderboard_BotsAreRankedWithPlayers(t *testing.T) {
	setLeaderboardBots(t, true)
	repo.ResetInMemoryLeaderboard()
	t.Cleanup(repo.ResetInMemoryLeaderboard)
	seedLeaderboardPlayer(1, "top_player", 100000)
	seedLeaderboardPlayer(2, "mid_player", 3000)
	seedLeaderboardPlayer(3, "new_player", 0)

	var items []dto.LeaderboardItemDTO
	for page := 1; ; page++ {
		res, _, err := GetLeaderboard(context.Background(), 2, &dto.LeaderboardFilterDTO{
			TimeRange: dto.TimeRangeMonthly, Page: page, PageSize: 10,
		})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if res.TotalCount != 28 {
			t.Fatalf("total_count = %d, want 3 players and 25 bots", res.TotalCount)
		}
		items = append(items, res.Items...)
		if res.HasMore {
			continue
		}

		seen := map[string]bool{}
		for i, item := range items {
			if item.Rank != i+1 {
				t.Errorf("item %d has rank %d", i+1, item.Rank)
			}
			if i > 0 && item.Score > items[i-1].Score {
				t.Errorf("rank %d has more points than rank %d", i+1, i)
			}
			if seen[item.UserID] {
				t.Errorf("%s is listed twice", item.UserID)
			}
			seen[item.UserID] = true
			if item.IsCurrentUser && (res.CurrentUserRank == nil || *res.CurrentUserRank != item.Rank) {
				t.Errorf("current_user_rank = %v, want %d", res.CurrentUserRank, item.Rank)
			}
			if strings.HasPrefix(item.UserID, "bot-") && item.IsCurrentUser {
				t.Errorf("bot %s is marked as the current player", item.DisplayName)
			}
		}
		if len(items) != 28 {
			t.Fatalf("the pages list %d players, want 28", len(items))
		}
		if items[0].DisplayName != "top_player" || items[27].DisplayName != "new_player" {
			t.Errorf("first is %s and last is %s, want top_player and new_player", items[0].DisplayName, items[27].DisplayName)
		}
		if res.CurrentUserRank == nil || *res.CurrentUserRank <= 2 || *res.CurrentUserRank >= 28 {
			t.Errorf("mid_player's rank = %v, want it among the bots", res.CurrentUserRank)
		}
		return
	}
}

func TestLeaderboard_RealPlayerRanksAboveBotOnATie(t *testing.T) {
	repo.ResetInMemoryLeaderboard()
	t.Cleanup(repo.ResetInMemoryLeaderboard)
	seedLeaderboardPlayer(1, "real_player", 100)

	bot := repo.LeaderboardBot{ClientID: -1, UserID: "bot-01", DisplayName: "Aarav", Score: 100, LatestActivity: time.Now().UTC()}
	res, err := repo.GetLeaderboard(context.Background(), &dto.LeaderboardFilterDTO{
		TimeRange: dto.TimeRangeWeekly, Page: 1, PageSize: 10,
	}, 1, []repo.LeaderboardBot{bot})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || res.Items[0].DisplayName != "real_player" || res.Items[1].UserID != "bot-01" {
		t.Errorf("items = %+v, want the real player first", res.Items)
	}
}

func TestLeaderboard_BotsSwitchedOff(t *testing.T) {
	setLeaderboardBots(t, false)
	repo.ResetInMemoryLeaderboard()
	t.Cleanup(repo.ResetInMemoryLeaderboard)
	seedLeaderboardPlayer(1, "real_player", 100)

	res, _, err := GetLeaderboard(context.Background(), 1, &dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeAllTime})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalCount != 1 || len(res.Items) != 1 {
		t.Errorf("got %d players, want only the real one", res.TotalCount)
	}
}
