package repo

import (
	"context"
	"errors"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"gorm.io/gorm"
)

func GetProfileByClientID(ctx context.Context, clientID int) (*models.Profile, error) {
	if cached, ok := cache.GetCachedProfile(ctx, clientID); ok && cached != nil {
		return cached, nil
	}
	db := GetDB()
	if db == nil {
		return &models.Profile{
			ClientID: clientID,
			FullName: "Player",
			Level:    1,
		}, nil
	}
	var profile models.Profile
	err := db.WithContext(ctx).
		Where("id = ?", clientID).
		First(&profile).Error
	if err != nil {
		return nil, err
	}
	_ = cache.SetCachedProfile(ctx, &profile)
	return &profile, nil
}

// UpdateProfileColumns writes only the named columns. Balances, XP and
// level change concurrently and must never be written from a profile read
// earlier (it may be a cached copy).
func UpdateProfileColumns(ctx context.Context, profile *models.Profile, columns ...string) error {
	db := GetDB()
	if db == nil {
		return nil
	}
	if err := updateProfileColumns(db.WithContext(ctx), profile, columns); err != nil {
		return err
	}
	_ = cache.InvalidateCachedProfile(ctx, profile.ClientID)
	return nil
}

func updateProfileColumns(db *gorm.DB, profile *models.Profile, columns []string) error {
	return db.Model(&models.Profile{}).
		Where("id = ?", profile.ClientID).
		Select(append([]string{"updated_at"}, columns...)).
		Updates(profile).Error
}

// editableProfileColumns are the columns the profile screens may change.
var editableProfileColumns = []string{"full_name", "avatar_id", "avatar_url", "class", "board", "subjects", "is_onboarded"}

// ErrDisplayNameTaken is returned when another client already owns the display name.
var ErrDisplayNameTaken = errors.New("display name already taken")

// SaveProfileWithDisplayName persists the profile and, when displayName is non-nil,
// writes it to both clients.username (returned by the session endpoint) and
// client_profiles.full_name in one transaction. Uniqueness is decided by the
// uq_clients_display_name_ci index (lower(trim(username))), so concurrent requests
// for one name cannot both succeed; the loser is rolled back with ErrDisplayNameTaken.
func SaveProfileWithDisplayName(ctx context.Context, profile *models.Profile, displayName *string) error {
	db := GetDB()
	if db == nil {
		return errors.New("database unavailable")
	}
	err := inTx(ctx, func(tx *gorm.DB) error {
		if displayName != nil {
			profile.FullName = *displayName
			if err := tx.Model(&models.Client{}).
				Where("id = ?", profile.ClientID).
				Updates(map[string]any{"username": *displayName, "updated_at": time.Now().UTC()}).Error; err != nil {
				return err
			}
		}
		return updateProfileColumns(tx, profile, editableProfileColumns)
	})
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrDisplayNameTaken
		}
		return err
	}
	_ = cache.InvalidateCachedProfile(ctx, profile.ClientID)
	return nil
}

func RecordDailyActivity(ctx context.Context, clientID int, dateStr string) error {
	db := GetDB()
	if db == nil {
		return nil
	}
	return db.WithContext(ctx).Exec(
		`INSERT INTO client_activity_days (client_id, day) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		clientID, dateStr).Error
}

// lastSevenDaysSQL selects the player's active days from the last week as
// 'YYYY-MM-DD' text. Production is PostgreSQL and runs the first query, exactly as
// it always has. The tests run on SQLite (which has neither to_char nor ::date), so
// they get an equivalent query; the day column holds ISO dates in both.
func lastSevenDaysSQL(dialect string) string {
	if dialect == "postgres" {
		return `SELECT to_char(day, 'YYYY-MM-DD') FROM client_activity_days WHERE client_id = ? AND day > ?::date - 7`
	}
	return `SELECT substr(CAST(day AS TEXT), 1, 10) FROM client_activity_days WHERE client_id = ? AND day > date(?, '-7 days')`
}

func GetLast7DaysStreak(ctx context.Context, clientID int) ([]dto.DayStreakDTO, error) {
	db := GetDB()
	if db == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	var activeDays []string
	err := db.WithContext(ctx).Raw(lastSevenDaysSQL(db.Dialector.Name()),
		clientID, now.Format("2006-01-02")).
		Scan(&activeDays).Error
	if err != nil {
		return nil, err
	}
	active := make(map[string]bool, len(activeDays))
	for _, d := range activeDays {
		active[d] = true
	}

	// Past 7 days, oldest to newest (T-6 .. T-0).
	result := make([]dto.DayStreakDTO, 7)
	for i := 6; i >= 0; i-- {
		d := now.AddDate(0, 0, -i)
		dateStr := d.Format("2006-01-02")
		result[6-i] = dto.DayStreakDTO{
			Date:      dateStr,
			Day:       d.Format("Mon"),
			Completed: active[dateStr],
		}
	}
	return result, nil
}
