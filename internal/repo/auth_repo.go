package repo

import (
	"context"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
)

func GetClientByEmail(ctx context.Context, email string) (*models.Client, error) {
	var client models.Client
	err := GetDB().WithContext(ctx).
		Where("LOWER(email) = LOWER(?) AND status != ?", email, "deleted").
		First(&client).Error
	if err != nil {
		return nil, err
	}
	return &client, nil
}

func GetClientByGoogleSub(ctx context.Context, googleSub string) (*models.Client, error) {
	var client models.Client
	err := GetDB().WithContext(ctx).
		Where("google_sub = ? AND status != ?", googleSub, "deleted").
		First(&client).Error
	if err != nil {
		return nil, err
	}
	return &client, nil
}

func LinkClientGoogleSub(ctx context.Context, id int, googleSub string) error {
	return GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"google_sub":    googleSub,
			"auth_provider": "google",
		}).Error
}

func GetClientByID(ctx context.Context, id int) (*models.Client, error) {
	var client models.Client
	err := GetDB().WithContext(ctx).
		Where("id = ? AND status != ?", id, "deleted").
		First(&client).Error
	if err != nil {
		return nil, err
	}
	return &client, nil
}

// GetClientContact is GetClientByID without the password hash and refresh token,
// for callers that only need the player's name and contact details.
func GetClientContact(ctx context.Context, id int) (*models.Client, error) {
	var client models.Client
	err := GetDB().WithContext(ctx).
		Select("id", "username", "email", "phone", "status").
		Where("id = ? AND status != ?", id, "deleted").
		Take(&client).Error
	if err != nil {
		return nil, err
	}
	return &client, nil
}

func CreateClient(ctx context.Context, client *models.Client) error {
	db := GetDB().WithContext(ctx)
	if client != nil && client.Password == "" {
		// Store NULL for OAuth-only accounts (migration 000011 dropped NOT NULL on password).
		return db.Omit("password").Create(client).Error
	}
	return db.Create(client).Error
}

func UpdateClientRefreshToken(ctx context.Context, id int, refreshToken *string) error {
	return GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("id = ?", id).
		Update("refresh_token", refreshToken).Error
}

func UpdateClientEmail(ctx context.Context, id int, email string) error {
	return GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("id = ?", id).
		Update("email", email).Error
}

func UpdateClientPassword(ctx context.Context, id int, hashedPassword string) error {
	return GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("id = ?", id).
		Update("password", hashedPassword).Error
}

func CheckEmailExists(ctx context.Context, email string) (bool, error) {
	var count int64
	err := GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("LOWER(email) = LOWER(?) AND status != ?", email, "deleted").
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// CheckUsernameExists matches the uq_clients_display_name_ci index: case-insensitive,
// ignoring surrounding spaces, and across all statuses (deleted accounts keep their name).
func CheckUsernameExists(ctx context.Context, username string) (bool, error) {
	var count int64
	err := GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("lower(trim(username)) = lower(trim(?))", username).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func CheckPhoneExists(ctx context.Context, phone string) (bool, error) {
	var count int64
	err := GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("phone = ? AND status != ?", phone, "deleted").
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func UpdateClientPhone(ctx context.Context, id int, phone *string) error {
	return GetDB().WithContext(ctx).
		Model(&models.Client{}).
		Where("id = ?", id).
		Update("phone", phone).Error
}
