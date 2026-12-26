package services

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
)

// Leaderboard bots are calculated, never stored. The games a bot "played" on a
// day depend only on its name and the date, so every server instance gets the
// same scores, no daily job is needed (AppSail scales to zero), and accounts and
// analytics hold real players only.

// botAllTimeDays is how far back "All Time" counts for a bot. Bots play for ever,
// so a full total would grow past what a real player could reach.
const botAllTimeDays = 30

// botGameLength is the number of questions (or boards) in a game, as in the app.
const botGameLength = 10

// botLevel is how often and how well a bot plays.
type botLevel struct {
	playChance float64 // chance of playing at all on a day
	maxGames   int     // games on a day it plays: 1 to maxGames
	accuracy   float64 // chance of getting a question right
}

var (
	botStrong = botLevel{playChance: 0.90, maxGames: 4, accuracy: 0.80}
	botSteady = botLevel{playChance: 0.78, maxGames: 3, accuracy: 0.70}
	botCasual = botLevel{playChance: 0.60, maxGames: 2, accuracy: 0.60}
	botRare   = botLevel{playChance: 0.35, maxGames: 2, accuracy: 0.50}
)

type leaderboardBot struct {
	name     string
	avatarID string // from AvatarCatalog in the app
	grade    int    // 11 or 12: which subjects it plays
	level    botLevel
}

// leaderboardBotRoster lists the bots. Add new ones at the end: a bot's public id
// is its position, and its games are seeded by its name.
var leaderboardBotRoster = []leaderboardBot{
	{"Aarav Kulkarni", "ninja", 12, botStrong},
	{"Zoya Shaikh", "owl", 11, botStrong},
	{"Pranav Kamble", "wizard", 12, botStrong},
	{"Ishita Bose", "fox", 11, botStrong},

	{"Siddhant Pawar", "user", 11, botSteady},
	{"Shruti Jadhav", "owl", 12, botSteady},
	{"Karthik Subramanian", "wizard", 11, botSteady},
	{"Kavya Menon", "user", 12, botSteady},
	{"Faizan Qureshi", "ninja", 11, botSteady},
	{"Neha Mishra", "fox", 12, botSteady},
	{"Vedant Patil", "user", 11, botSteady},
	{"Gurleen Sandhu", "wizard", 12, botSteady},

	{"Yash Gaikwad", "ninja", 11, botCasual},
	{"Riya Shinde", "user", 12, botCasual},
	{"Harsh Agarwal", "robot", 11, botCasual},
	{"Aditi Hegde", "owl", 12, botCasual},
	{"Manav Shah", "user", 11, botCasual},
	{"Sharon Fernandes", "fox", 12, botCasual},
	{"Nikhil Bhosale", "user", 11, botCasual},
	{"Krisha Desai", "owl", 12, botCasual},

	{"Soham Chatterjee", "user", 11, botRare},
	{"Rutuja Kale", "fox", 12, botRare},
	{"Samarth Naik", "robot", 11, botRare},
	{"Sakshi More", "user", 12, botRare},
	{"Dhruv Trivedi", "ninja", 11, botRare},

	{"Sanika Phadke", "owl", 12, botStrong},
	{"Harini Raghavan", "wizard", 12, botStrong},
	{"Ayesha Ansari", "fox", 12, botStrong},
	{"Simran Arora", "ninja", 12, botStrong},
	{"Mahi Solanki", "user", 12, botStrong},
}

type botSubject struct {
	id    string // subjects.code, the leaderboard's topic_id
	modes []string
}

// botModes lists each game as often as it should be picked. A subject without
// Match, or without Sudden Death and Match, uses the start of the list.
var botModes = []string{
	models.GameModeMCQ, models.GameModeMCQ, models.GameModeMCQ, models.GameModeMCQ, models.GameModeMCQ,
	models.GameModeSortItOut, models.GameModeSortItOut,
	models.GameModeSuddenDeath, models.GameModeSuddenDeath,
	models.GameModeMatchTheFollowing,
}

// botSubjects lists each grade's subjects with the games that have questions for
// them (seeds/sql in the migration repo), so a bot never scores in a game that
// real players can't play.
var botSubjects = map[int][]botSubject{
	11: {
		{"accounts", botModes},
		{"economics", botModes[:9]}, // no Match
		{"maths1", botModes[:7]},    // no Sudden Death or Match
		{"maths2", botModes[:7]},
		{"mental_maths", botModes},
	},
	12: {
		{"accounts12", botModes},
		{"economics12", botModes},
		{"maths1_12", botModes},
		{"maths2_12", botModes},
	},
}

type botGame struct {
	subject    string
	mode       string
	score      int
	finishedAt time.Time
}

// botGamesOn returns the games a bot plays on the UTC day starting at day.
func botGamesOn(bot leaderboardBot, day time.Time) []botGame {
	seed := sha256.Sum256(fmt.Appendf(nil, "%s|%s", bot.name, day.Format(time.DateOnly)))
	r := rand.New(rand.NewChaCha8(seed))

	if r.Float64() >= bot.level.playChance {
		return nil
	}
	games := make([]botGame, 1+r.IntN(bot.level.maxGames))
	for i := range games {
		subjects := botSubjects[bot.grade]
		subject := subjects[r.IntN(len(subjects))]
		mode := subject.modes[r.IntN(len(subject.modes))]
		games[i] = botGame{
			subject: subject.id,
			mode:    mode,
			score:   botGameScore(r, mode, bot.level.accuracy),
			// 01:30 to 17:30 UTC is 7 AM to 11 PM in India.
			finishedAt: day.Add(90*time.Minute + time.Duration(r.IntN(16*3600))*time.Second),
		}
	}
	return games
}

// botGameScore plays one game question by question under the real scoring rules.
func botGameScore(r *rand.Rand, mode string, accuracy float64) int {
	score, streak := 0, 0
	for range botGameLength {
		correct := r.Float64() < accuracy
		if correct {
			streak++
		} else {
			streak = 0
		}

		switch mode {
		case models.GameModeMCQ:
			score += CalculateMCQAnswerPoints(correct)
		case models.GameModeSuddenDeath:
			if !correct {
				return score // the first wrong answer ends the run
			}
			score += CalculateSuddenDeathAnswerPoints(correct, streak)
		case models.GameModeSortItOut:
			_, _, _, points := CalculateSortItOutPoints(correct, 1000+r.IntN(5000), streak)
			score += points
		case models.GameModeMatchTheFollowing:
			mistakes := 0
			if !correct {
				mistakes = 1 + r.IntN(3)
			}
			_, _, _, _, points := CalculateMatchBoardPoints(
				MatchPairsPerBoard, MatchPairsPerBoard, mistakes, 25, 13000+r.IntN(12000))
			score += points
		}
	}
	return score
}

// leaderboardBots returns the bots that have points on the filtered board at now.
// It returns none while bots are switched off (LEADERBOARD_BOTS_ENABLED).
func leaderboardBots(filter *dto.LeaderboardFilterDTO, now time.Time) []repo.LeaderboardBot {
	if config.AppConfig == nil || !config.AppConfig.Leaderboard.BotsEnabled {
		return nil
	}

	now = now.UTC()
	from := now.AddDate(0, 0, -botAllTimeDays)
	if start, _ := filter.CalculateTimeBounds(now); start != nil {
		from = *start
	}
	firstDay := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)

	bots := make([]repo.LeaderboardBot, 0, len(leaderboardBotRoster))
	for i, bot := range leaderboardBotRoster {
		row := repo.LeaderboardBot{
			ClientID:    -(i + 1),
			UserID:      fmt.Sprintf("bot-%02d", i+1),
			DisplayName: bot.name,
			AvatarID:    bot.avatarID,
		}
		for day := firstDay; !day.After(now); day = day.AddDate(0, 0, 1) {
			for _, g := range botGamesOn(bot, day) {
				if g.finishedAt.Before(from) || g.finishedAt.After(now) ||
					(filter.GameMode != "" && g.mode != filter.GameMode) ||
					(filter.SubjectID != "" && g.subject != filter.SubjectID) {
					continue
				}
				row.Score += g.score
				if g.finishedAt.After(row.LatestActivity) {
					row.LatestActivity = g.finishedAt
				}
			}
		}
		if row.Score > 0 {
			bots = append(bots, row)
		}
	}
	return bots
}
