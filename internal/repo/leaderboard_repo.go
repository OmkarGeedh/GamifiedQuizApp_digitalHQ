package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// In-memory storage for test isolation and fallback when database connection is nil
var (
	memLeaderboardMu      sync.RWMutex
	memClients            = make(map[int]*models.Client)
	memProfiles           = make(map[int]*models.Profile)
	memLeaderboardResults = make([]models.LeaderboardGameResult, 0)
	memSessionIDs         = make(map[string]bool)
)

// ResetInMemoryLeaderboard clears all in-memory test data for leaderboard testing.
func ResetInMemoryLeaderboard() {
	memLeaderboardMu.Lock()
	defer memLeaderboardMu.Unlock()
	memClients = make(map[int]*models.Client)
	memProfiles = make(map[int]*models.Profile)
	memLeaderboardResults = make([]models.LeaderboardGameResult, 0)
	memSessionIDs = make(map[string]bool)
}

// SeedInMemoryClient adds or updates a client in the in-memory test store.
func SeedInMemoryClient(client *models.Client) {
	memLeaderboardMu.Lock()
	defer memLeaderboardMu.Unlock()
	memClients[client.ID] = client
}

// SeedInMemoryProfile adds or updates a profile in the in-memory test store.
func SeedInMemoryProfile(profile *models.Profile) {
	memLeaderboardMu.Lock()
	defer memLeaderboardMu.Unlock()
	memProfiles[profile.ClientID] = profile
}

// RecordInMemoryLeaderboardResult stores a game result idempotently in memory.
func RecordInMemoryLeaderboardResult(res *models.LeaderboardGameResult) error {
	if res == nil || res.SessionID == "" {
		return nil
	}
	memLeaderboardMu.Lock()
	defer memLeaderboardMu.Unlock()

	if memSessionIDs[res.SessionID] {
		// Idempotency: skip duplicate session
		return nil
	}
	memSessionIDs[res.SessionID] = true
	memLeaderboardResults = append(memLeaderboardResults, *res)
	return nil
}

// RecordLeaderboardResult persists a completed game session into the database or memory.
func RecordLeaderboardResult(ctx context.Context, result *models.LeaderboardGameResult) error {
	if result == nil || result.SessionID == "" {
		return nil
	}
	db := GetDB()
	if db == nil {
		return RecordInMemoryLeaderboardResult(result)
	}

	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "session_id"}},
		DoNothing: true,
	}).Create(result).Error
}

// dbLeaderboardRow represents the raw SQL query scan target.
type dbLeaderboardRow struct {
	TotalCount     int64      `gorm:"column:total_count"`
	Rank           int        `gorm:"column:rank"`
	ClientID       int        `gorm:"column:client_id"`
	UserID         string     `gorm:"column:user_id"`
	DisplayName    string     `gorm:"column:display_name"`
	AvatarID       string     `gorm:"column:avatar_id"`
	AvatarURL      *string    `gorm:"column:avatar_url"`
	Score          int        `gorm:"column:score"`
	LatestActivity *time.Time `gorm:"column:latest_activity"`
}

// LeaderboardBot is a computed leaderboard row, already scored for the requested
// filter. Bots have no row in clients. The JSON names are the columns the
// leaderboard query reads.
type LeaderboardBot struct {
	ClientID       int       `json:"client_id"` // negative, so never a real client
	UserID         string    `json:"user_id"`
	DisplayName    string    `json:"display_name"`
	AvatarID       string    `json:"avatar_id"`
	Score          int       `json:"score"`
	LatestActivity time.Time `json:"latest_activity"`
}

// leaderboardTTL is how old the shared board may be. The caller's own score is
// always read live.
const leaderboardTTL = 30 * time.Second

// leaderboardPage is one page of the board, the same for every player.
type leaderboardPage struct {
	Rows  []dbLeaderboardRow
	Total int64
}

// scoreCount is how many real players have exactly Score points.
type scoreCount struct {
	Score int
	N     int
}

// GetLeaderboard retrieves a ranked, filtered, paginated leaderboard of the active
// clients and the given bots. The page and the score counts are shared by all
// players for leaderboardTTL, because ranking reads every player.
func GetLeaderboard(ctx context.Context, filter *dto.LeaderboardFilterDTO, currentClientID int, bots []LeaderboardBot) (*dto.LeaderboardResponseDTO, error) {
	db := GetDB()
	if db == nil {
		return getLeaderboardInMemory(filter, currentClientID, bots)
	}

	key := fmt.Sprintf("%s:bots%d:%d:%d", leaderboardKey(filter), len(bots), filter.Page, filter.PageSize)
	page, err := cache.Snapshot(ctx, key, leaderboardTTL, func(ctx context.Context) (leaderboardPage, error) {
		return loadLeaderboardPage(ctx, db, filter, bots)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch leaderboard page: %w", err)
	}

	items := make([]dto.LeaderboardItemDTO, len(page.Rows))
	var currentUserRank *int
	for i, r := range page.Rows {
		isCurrent := currentClientID > 0 && r.ClientID == currentClientID
		if isCurrent {
			rank := r.Rank
			currentUserRank = &rank
		}
		items[i] = dto.LeaderboardItemDTO{
			Rank:          r.Rank,
			UserID:        r.UserID,
			DisplayName:   r.DisplayName,
			AvatarID:      r.AvatarID,
			AvatarURL:     r.AvatarURL,
			Score:         r.Score,
			IsCurrentUser: isCurrent,
		}
	}

	if currentUserRank == nil && currentClientID > 0 {
		score, rank, err := standing(ctx, db, filter, currentClientID)
		if err != nil {
			return nil, fmt.Errorf("failed to rank player: %w", err)
		}
		for _, b := range bots {
			if b.Score > score {
				rank++
			}
		}
		currentUserRank = &rank
	}

	return &dto.LeaderboardResponseDTO{
		Items:           items,
		Page:            filter.Page,
		PageSize:        filter.PageSize,
		TotalCount:      page.Total,
		HasMore:         int64(filter.Page*filter.PageSize) < page.Total,
		CurrentUserRank: currentUserRank,
	}, nil
}

// WeeklyStanding returns the player's points in the last 7 days and their rank
// among real players (bots are not counted).
func WeeklyStanding(ctx context.Context, clientID int) (score, rank int, err error) {
	db := GetDB()
	if db == nil {
		return 0, 1, nil
	}
	return standing(ctx, db, &dto.LeaderboardFilterDTO{TimeRange: dto.TimeRangeWeekly}, clientID)
}

// standing returns a player's live score and 1 + the number of real players with
// more points, so players with equal points share a rank.
func standing(ctx context.Context, db *gorm.DB, filter *dto.LeaderboardFilterDTO, clientID int) (score, rank int, err error) {
	where, args := leaderboardWhere(filter)
	own := "WHERE client_id = ?"
	if where != "" {
		own = where + " AND client_id = ?"
	}
	if err := db.WithContext(ctx).Raw(`SELECT COALESCE(SUM(final_score), 0) FROM leaderboard_game_results `+own,
		append(args, clientID)...).Scan(&score).Error; err != nil {
		return 0, 0, err
	}

	counts, err := cache.Snapshot(ctx, leaderboardKey(filter)+":scores", leaderboardTTL, func(ctx context.Context) ([]scoreCount, error) {
		where, args := leaderboardWhere(filter)
		var rows []scoreCount
		err := db.WithContext(ctx).Raw(`
SELECT s.score, COUNT(*) AS n
FROM (SELECT client_id, SUM(final_score) AS score FROM leaderboard_game_results `+where+` GROUP BY client_id) s
JOIN clients c ON c.id = s.client_id AND c.status = 'active'
GROUP BY s.score`, args...).Scan(&rows).Error
		return rows, err
	})
	if err != nil {
		return 0, 0, err
	}
	rank = 1
	for _, c := range counts {
		if c.Score > score {
			rank += c.N
		}
	}
	return score, rank, nil
}

func leaderboardKey(f *dto.LeaderboardFilterDTO) string {
	return fmt.Sprintf("quiz:leaderboard:%s:%s:%s", f.TimeRange, f.GameMode, f.SubjectID)
}

// leaderboardWhere turns the filter into a WHERE clause on leaderboard_game_results.
func leaderboardWhere(filter *dto.LeaderboardFilterDTO) (string, []any) {
	var conditions []string
	var args []any
	start, end := filter.CalculateTimeBounds(time.Now().UTC())
	if start != nil {
		conditions, args = append(conditions, "completed_at >= ?"), append(args, *start)
	}
	if end != nil {
		conditions, args = append(conditions, "completed_at < ?"), append(args, *end)
	}
	if filter.GameMode != "" {
		conditions, args = append(conditions, "game_mode = ?"), append(args, filter.GameMode)
	}
	if filter.SubjectID != "" {
		conditions, args = append(conditions, "topic_id = ?"), append(args, filter.SubjectID)
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

// loadLeaderboardPage ranks every active player and the bots in PostgreSQL. Ties:
// real players before bots, then latest activity, display name and client id.
func loadLeaderboardPage(ctx context.Context, db *gorm.DB, filter *dto.LeaderboardFilterDTO, bots []LeaderboardBot) (leaderboardPage, error) {
	where, args := leaderboardWhere(filter)
	if bots == nil {
		bots = []LeaderboardBot{} // "[]": jsonb_to_recordset rejects "null"
	}
	botsJSON, err := json.Marshal(bots)
	if err != nil {
		return leaderboardPage{}, fmt.Errorf("failed to encode leaderboard bots: %w", err)
	}
	offset := (filter.Page - 1) * filter.PageSize
	args = append(args, string(botsJSON), offset, offset+filter.PageSize)

	query := `
WITH user_scores AS (
    SELECT 
        client_id,
        SUM(final_score) AS score,
        MAX(completed_at) AS latest_activity
    FROM leaderboard_game_results
    ` + where + `
    GROUP BY client_id
),
players AS (
    SELECT 
        c.id AS client_id,
        c.uuid::text AS user_id,
        COALESCE(NULLIF(TRIM(c.full_name), ''), NULLIF(TRIM(c.username), ''), 'Player') AS display_name,
        COALESCE(NULLIF(TRIM(c.avatar_id), ''), 'user') AS avatar_id,
        c.avatar_url,
        COALESCE(s.score, 0)::int AS score,
        s.latest_activity,
        false AS is_bot
    FROM clients c
    LEFT JOIN user_scores s ON s.client_id = c.id
    WHERE c.status = 'active'
    UNION ALL
    SELECT client_id, user_id, display_name, avatar_id, NULL, score, latest_activity, true
    FROM jsonb_to_recordset(?::jsonb) AS bots (
        client_id int, user_id text, display_name text, avatar_id text,
        score int, latest_activity timestamptz
    )
),
ranked_leaderboard AS (
    SELECT 
        *,
        ROW_NUMBER() OVER (
            ORDER BY 
                score DESC,
                is_bot ASC,
                latest_activity DESC NULLS LAST,
                display_name ASC,
                client_id ASC
        ) AS rank,
        COUNT(*) OVER () AS total_count
    FROM players
)
SELECT rank, client_id, user_id, display_name, avatar_id, avatar_url, score, latest_activity, total_count
FROM ranked_leaderboard
WHERE rank > ? AND rank <= ?
ORDER BY rank ASC
`
	var page leaderboardPage
	if err := db.WithContext(ctx).Raw(query, args...).Scan(&page.Rows).Error; err != nil {
		return leaderboardPage{}, err
	}
	if len(page.Rows) > 0 {
		page.Total = page.Rows[0].TotalCount
		return page, nil
	}
	// Past the last page: no row carries the total.
	err = db.WithContext(ctx).Table("clients").Where("status = ?", "active").Count(&page.Total).Error
	page.Total += int64(len(bots))
	return page, err
}

// getLeaderboardInMemory implements the exact same ranking, tie-breaking, filtering,
// and pagination rules in memory for hermetic testing and DB-less environments.
func getLeaderboardInMemory(filter *dto.LeaderboardFilterDTO, currentClientID int, bots []LeaderboardBot) (*dto.LeaderboardResponseDTO, error) {
	memLeaderboardMu.RLock()
	defer memLeaderboardMu.RUnlock()

	now := time.Now().UTC()
	startTime, endTime := filter.CalculateTimeBounds(now)

	// 1. Gather all active eligible clients
	type candidate struct {
		clientID       int
		userID         string
		displayName    string
		avatarID       string
		avatarURL      *string
		score          int
		latestActivity *time.Time
		isBot          bool
	}

	var candidates []candidate
	for clientID, client := range memClients {
		// Only active clients are eligible
		if client.Status != "active" {
			continue
		}

		profile := memProfiles[clientID]
		userID := fmt.Sprintf("usr_%d", clientID)
		displayName := client.Username
		avatarID := "user"
		var avatarURL *string

		if profile != nil {
			if profile.UUID != "" {
				userID = profile.UUID
			}
			if strings.TrimSpace(profile.FullName) != "" {
				displayName = strings.TrimSpace(profile.FullName)
			}
			if strings.TrimSpace(profile.AvatarID) != "" {
				avatarID = strings.TrimSpace(profile.AvatarID)
			}
			if profile.AvatarURL != "" {
				url := profile.AvatarURL
				avatarURL = &url
			}
		}
		if strings.TrimSpace(displayName) == "" {
			displayName = "Player"
		}

		// Calculate user's score from matching results
		score := 0
		var latest *time.Time
		for _, res := range memLeaderboardResults {
			if res.ClientID != clientID {
				continue
			}
			// Apply time boundaries
			if startTime != nil && res.CompletedAt.Before(*startTime) {
				continue
			}
			if endTime != nil && !res.CompletedAt.Before(*endTime) {
				continue
			}
			// Apply game mode filter
			if filter.GameMode != "" && res.GameMode != filter.GameMode {
				continue
			}
			// Apply subject filter
			if filter.SubjectID != "" && res.TopicID != filter.SubjectID {
				continue
			}

			score += res.FinalScore
			if latest == nil || res.CompletedAt.After(*latest) {
				t := res.CompletedAt
				latest = &t
			}
		}

		candidates = append(candidates, candidate{
			clientID:       clientID,
			userID:         userID,
			displayName:    displayName,
			avatarID:       avatarID,
			avatarURL:      avatarURL,
			score:          score,
			latestActivity: latest,
		})
	}
	for _, b := range bots {
		candidates = append(candidates, candidate{
			clientID:       b.ClientID,
			userID:         b.UserID,
			displayName:    b.DisplayName,
			avatarID:       b.AvatarID,
			score:          b.Score,
			latestActivity: &b.LatestActivity,
			isBot:          true,
		})
	}

	totalCount := int64(len(candidates))

	// 2. Deterministic sort:
	// a. score DESC
	// b. real players before bots
	// c. latestActivity DESC (non-nil before nil)
	// d. displayName ASC
	// e. clientID ASC
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].isBot != candidates[j].isBot {
			return !candidates[i].isBot
		}
		// Tie-breaker: latest qualifying activity
		if candidates[i].latestActivity != nil && candidates[j].latestActivity != nil {
			if !candidates[i].latestActivity.Equal(*candidates[j].latestActivity) {
				return candidates[i].latestActivity.After(*candidates[j].latestActivity)
			}
		} else if candidates[i].latestActivity != nil {
			return true
		} else if candidates[j].latestActivity != nil {
			return false
		}
		// Tie-breaker: display name alphabetical
		if candidates[i].displayName != candidates[j].displayName {
			return candidates[i].displayName < candidates[j].displayName
		}
		// Tie-breaker: stable client ID
		return candidates[i].clientID < candidates[j].clientID
	})

	// 3. Find current user rank across entire sorted candidates
	var currentUserRank *int
	if currentClientID > 0 {
		for i, c := range candidates {
			if c.clientID == currentClientID {
				r := i + 1
				currentUserRank = &r
				break
			}
		}
	}

	// 4. Slice for pagination
	offset := (filter.Page - 1) * filter.PageSize
	items := make([]dto.LeaderboardItemDTO, 0)
	if offset < len(candidates) {
		end := offset + filter.PageSize
		if end > len(candidates) {
			end = len(candidates)
		}
		paged := candidates[offset:end]
		for i, c := range paged {
			rank := offset + i + 1
			isCurrent := currentClientID > 0 && c.clientID == currentClientID
			items = append(items, dto.LeaderboardItemDTO{
				Rank:          rank,
				UserID:        c.userID,
				DisplayName:   c.displayName,
				AvatarID:      c.avatarID,
				AvatarURL:     c.avatarURL,
				Score:         c.score,
				IsCurrentUser: isCurrent,
			})
		}
	}

	hasMore := int64(filter.Page*filter.PageSize) < totalCount

	return &dto.LeaderboardResponseDTO{
		Items:           items,
		Page:            filter.Page,
		PageSize:        filter.PageSize,
		TotalCount:      totalCount,
		HasMore:         hasMore,
		CurrentUserRank: currentUserRank,
	}, nil
}
