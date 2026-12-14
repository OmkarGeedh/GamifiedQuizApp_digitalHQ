package services

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
	"google.golang.org/api/idtoken"
	"gorm.io/gorm"
)

func setupGoogleAuthTest(t *testing.T, webClientID string) *gorm.DB {
	t.Helper()
	db := testutil.NewDB(t)
	prevCfg := config.AppConfig
	config.AppConfig = &config.Config{
		Server: config.ServerConfig{
			JWTSecret:             "test-jwt-secret-1234567890",
			JWTAccessTokenExpiry:  24 * time.Hour,
			JWTRefreshTokenExpiry: 48 * time.Hour,
			GoogleWebClientID:     webClientID,
		},
	}
	t.Cleanup(func() {
		config.AppConfig = prevCfg
	})
	return db
}

func TestGoogleLoginService_CreatesNewClientAndLogsInExisting(t *testing.T) {
	setupGoogleAuthTest(t, "test-web-client-id.apps.googleusercontent.com")

	prevValidator := googleIDTokenValidator
	t.Cleanup(func() { googleIDTokenValidator = prevValidator })

	googleIDTokenValidator = func(_ context.Context, tok, aud string) (*idtoken.Payload, error) {
		if tok != "valid-token" || aud != "test-web-client-id.apps.googleusercontent.com" {
			return nil, errors.New("bad token")
		}
		return &idtoken.Payload{
			Subject: "google-sub-12345",
			Claims: map[string]any{
				"email":          "Student@Example.com",
				"email_verified": true,
				"name":           "Ada Lovelace",
			},
		}, nil
	}

	// 1. First sign-in creates account + profile
	access1, refresh1, client1, status1, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "valid-token"},
	)
	if err != nil {
		t.Fatalf("unexpected error on first sign-in: %v", err)
	}
	if status1 != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", status1)
	}
	if access1 == "" || refresh1 == "" {
		t.Fatal("expected non-empty access and refresh tokens")
	}
	if client1.Email != "student@example.com" || client1.Username != "Ada Lovelace" {
		t.Fatalf("unexpected client: %+v", client1)
	}
	if client1.AuthProvider != "google" || client1.GoogleSub == nil || *client1.GoogleSub != "google-sub-12345" {
		t.Fatalf("expected google auth_provider and google_sub, got provider=%q sub=%v", client1.AuthProvider, client1.GoogleSub)
	}

	// 2. Second sign-in reuses existing client
	access2, refresh2, client2, status2, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "valid-token"},
	)
	if err != nil {
		t.Fatalf("unexpected error on second sign-in: %v", err)
	}
	if status2 != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", status2)
	}
	if client2.ID != client1.ID {
		t.Fatalf("expected same client ID %d, got %d", client1.ID, client2.ID)
	}
	if access2 == "" || refresh2 == "" {
		t.Fatal("expected non-empty tokens on repeat sign-in")
	}
}

func TestGoogleLoginService_HandlesUsernameCollision(t *testing.T) {
	db := setupGoogleAuthTest(t, "test-web-client-id")

	// Pre-populate an existing user with the same display name
	testutil.SeedClient(t, db, "Ada Lovelace")

	prevValidator := googleIDTokenValidator
	t.Cleanup(func() { googleIDTokenValidator = prevValidator })
	googleIDTokenValidator = func(_ context.Context, _, _ string) (*idtoken.Payload, error) {
		return &idtoken.Payload{
			Claims: map[string]any{
				"email":          "newada@example.com",
				"email_verified": true,
				"name":           "Ada Lovelace",
			},
		}, nil
	}

	_, _, client, status, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "tok"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", status)
	}
	if client.Username == "Ada Lovelace" {
		t.Fatal("expected suffixed username on collision")
	}
}

func TestGoogleLoginService_RejectsInvalidAndUnconfigured(t *testing.T) {
	setupGoogleAuthTest(t, "")
	_, _, _, status, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "tok"},
	)
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when unconfigured, got %d (%v)", status, err)
	}

	setupGoogleAuthTest(t, "test-web-client-id")
	prevValidator := googleIDTokenValidator
	t.Cleanup(func() { googleIDTokenValidator = prevValidator })
	googleIDTokenValidator = func(_ context.Context, _, _ string) (*idtoken.Payload, error) {
		return &idtoken.Payload{
			Claims: map[string]any{
				"email":          "unverified@example.com",
				"email_verified": false,
			},
		}, nil
	}

	_, _, _, status, err = GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "tok"},
	)
	if err == nil || status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unverified email, got %d (%v)", status, err)
	}
}
