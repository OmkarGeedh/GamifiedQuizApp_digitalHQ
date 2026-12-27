package dto

import (
	"errors"
	"strings"
	"time"
)

// -----------------------------------------------------------------------------
// LOGIN DTOs
// -----------------------------------------------------------------------------

type LoginRequest struct {
	Email    string `json:"email" binding:"required"`
	Password string `json:"password" binding:"required"`
}

func (r *LoginRequest) Validate() error {
	r.Email = strings.TrimSpace(r.Email)
	if r.Email == "" {
		return errors.New("email is required")
	}
	if r.Password == "" {
		return errors.New("password is required")
	}
	return nil
}

type GoogleLoginRequest struct {
	IDToken string `json:"idToken" binding:"required"`
}

func (r *GoogleLoginRequest) Validate() error {
	r.IDToken = strings.TrimSpace(r.IDToken)
	if r.IDToken == "" {
		return errors.New("idToken is required")
	}
	return nil
}

type LoginSuccessResponse struct {
	AccessToken  string                 `json:"accessToken"`
	RefreshToken string                 `json:"refreshToken"`
	TokenType    string                 `json:"tokenType"`
	ExpiresIn    int                    `json:"expiresIn"`
	Client       *ClientSessionResponse `json:"client,omitempty"`
	Message      string                 `json:"message,omitempty"`
}

// -----------------------------------------------------------------------------
// SESSION DTOs
// -----------------------------------------------------------------------------

type ClientVerifySessionResponse struct {
	Active bool   `json:"active"`
	Status string `json:"status,omitempty"`
}

type ClientSessionResponse struct {
	ID        int       `json:"id"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	Phone     *string   `json:"phone,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// -----------------------------------------------------------------------------
// PASSWORD CHANGE DTOs
// -----------------------------------------------------------------------------

type ChangePasswordRequest struct {
	OldPassword string `json:"oldPassword" binding:"required"`
	NewPassword string `json:"newPassword" binding:"required"`
}

func (r *ChangePasswordRequest) Validate() error {
	if r.OldPassword == "" {
		return errors.New("old password is required")
	}
	if len(r.NewPassword) < 6 {
		return errors.New("new password must be at least 6 characters long")
	}
	return nil
}

type ChangePasswordVerifyRequest struct {
	OTP string `json:"otp" binding:"required"`
}

func (r *ChangePasswordVerifyRequest) Validate() error {
	r.OTP = strings.TrimSpace(r.OTP)
	if r.OTP == "" {
		return errors.New("otp is required")
	}
	return nil
}

// ChangePasswordStash is a password change waiting for its code. It holds the hash
// of the new password, never the password itself.
type ChangePasswordStash struct {
	OTP          string    `json:"otp"`
	PasswordHash string    `json:"passwordHash"`
	Attempts     int       `json:"attempts"` // wrong codes so far
	ExpiresAt    time.Time `json:"expiresAt"`
}
