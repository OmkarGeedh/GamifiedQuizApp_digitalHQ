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

func TestGoogleLoginService_LinksCaseInsensitiveEmailAndProtectsPasswordLogin(t *testing.T) {
	db := setupGoogleAuthTest(t, "test-web-client-id")

	// Seed an existing local user with mixed-case email.
	if err := db.Exec(
		`INSERT INTO clients (username, email, password, auth_provider, status, full_name, created_at, updated_at)
		 VALUES ('MixedUser', 'MixedCase@Example.com', 'hashed-pwd', 'local', 'active', 'MixedUser', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
	).Error; err != nil {
		t.Fatalf("seed mixed-case client: %v", err)
	}

	prevValidator := googleIDTokenValidator
	t.Cleanup(func() { googleIDTokenValidator = prevValidator })
	googleIDTokenValidator = func(_ context.Context, tok, _ string) (*idtoken.Payload, error) {
		if tok == "link-existing" {
			return &idtoken.Payload{
				Subject: "sub-mixed-1",
				Claims: map[string]any{
					"email":          "mixedcase@example.com",
					"email_verified": "true",
					"name":           "Mixed User",
				},
			}, nil
		}
		return &idtoken.Payload{
			Subject: "sub-short-name",
			Claims: map[string]any{
				"email":          "shorty@example.com",
				"email_verified": true,
				"name":           "A",
			},
		}, nil
	}

	// 1. Existing mixed-case email user gets linked rather than creating a duplicate row.
	_, _, linked, status, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "link-existing"},
	)
	if err != nil {
		t.Fatalf("expected link to succeed, got %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("expected 200 OK for linked user, got %d", status)
	}
	if linked.Username != "MixedUser" || linked.AuthProvider != "google" || linked.GoogleSub == nil || *linked.GoogleSub != "sub-mixed-1" {
		t.Fatalf("unexpected linked user: %+v", linked)
	}

	// 2. New Google user with 1-char name falls back to email local part (>= 2 chars) and has NULL/empty password.
	_, _, created, status, err := GoogleLoginService(
		context.Background(),
		&dto.GoogleLoginRequest{IDToken: "new-short"},
	)
	if err != nil {
		t.Fatalf("expected new Google user creation, got %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", status)
	}
	if created.Username != "shorty" {
		t.Fatalf("expected fallback username 'shorty', got %q", created.Username)
	}
	if created.Password != "" {
		t.Fatalf("expected empty password for OAuth-only user, got non-empty")
	}

	// Password login on an OAuth-only account should direct user to Google Sign-In.
	_, _, _, loginStatus, loginErr := LoginService(
		context.Background(),
		&dto.LoginRequest{Email: "shorty@example.com", Password: "any-password"},
	)
	if loginStatus != http.StatusUnauthorized || loginErr == nil || loginErr.Error() != "this account uses Google Sign-In. Please continue with Google" {
		t.Fatalf("unexpected password login response for OAuth-only account: status=%d err=%v", loginStatus, loginErr)
	}
}

// googleAccount makes every Google sign-in in the test come from this Google account.
func googleAccount(t *testing.T, sub, email string) {
	t.Helper()
	prev := googleIDTokenValidator
	t.Cleanup(func() { googleIDTokenValidator = prev })
	googleIDTokenValidator = func(_ context.Context, _, _ string) (*idtoken.Payload, error) {
		return &idtoken.Payload{Subject: sub, Claims: map[string]any{"email": email, "email_verified": true, "name": "Owner"}}, nil
	}
}

// The email of a password sign-up is never checked, so it may be somebody else's. Once the
// owner signs in with Google it is their account, and the first password no longer opens it.
func TestGoogleLoginService_TakesOverAPasswordAccountWithTheSameEmail(t *testing.T) {
	setupGoogleAuthTest(t, "test-web-client-id")
	ctx := context.Background()
	login := &dto.LoginRequest{Email: "owner@example.com", Password: "strangers-pass"}

	_, strangerRefresh, stranger, _, err := SignupDirectService(ctx,
		&dto.SignupSendCodeRequest{DisplayName: "Stranger", Email: login.Email, Password: login.Password})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, status, err := LoginService(ctx, login); status != http.StatusOK {
		t.Fatalf("password login before Google: %d %v, want 200", status, err)
	}

	googleAccount(t, "owner-sub", "Owner@Example.com")
	_, ownerRefresh, owner, status, err := GoogleLoginService(ctx, &dto.GoogleLoginRequest{IDToken: "tok"})
	if status != http.StatusOK || err != nil {
		t.Fatalf("google sign-in: %d %v", status, err)
	}
	if owner.ID != stranger.ID {
		t.Errorf("google opened account %d, want the existing account %d", owner.ID, stranger.ID)
	}

	if _, _, _, status, err := LoginService(ctx, login); status != http.StatusUnauthorized || err == nil || err.Error() != errUseGoogle.Error() {
		t.Errorf("password login after Google: %d %v, want 401 %q", status, err, errUseGoogle)
	}
	if _, status, _ := RefreshTokenService(ctx, strangerRefresh); status != http.StatusUnauthorized {
		t.Errorf("the stranger's refresh token: %d, want 401", status)
	}
	if _, status, err := RefreshTokenService(ctx, ownerRefresh); status != http.StatusOK {
		t.Errorf("the owner's refresh token: %d %v, want 200", status, err)
	}
	if _, status, _ := ChangePasswordRequestService(ctx, owner.ID, &dto.ChangePasswordRequest{OldPassword: login.Password, NewPassword: "another-pass"}); status != http.StatusBadRequest {
		t.Errorf("changing the unused password: %d, want 400", status)
	}

	// A password login that was checked just before the link and gets its tokens after it.
	_, lateRefresh, err := GenerateTokensForClient(ctx, stranger)
	if err != nil {
		t.Fatal(err)
	}
	if _, status, _ := RefreshTokenService(ctx, lateRefresh); status != http.StatusUnauthorized {
		t.Errorf("refresh token of a login that overlapped with the link: %d, want 401", status)
	}
}

// Without a saved link the old password would keep working, so the sign-in must fail.
func TestGoogleLoginService_FailsWhenTheLinkCannotBeSaved(t *testing.T) {
	db := setupGoogleAuthTest(t, "test-web-client-id")
	ctx := context.Background()
	if _, _, _, _, err := SignupDirectService(ctx,
		&dto.SignupSendCodeRequest{DisplayName: "Stranger", Email: "owner@example.com", Password: "strangers-pass"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER no_link BEFORE UPDATE OF google_sub ON clients BEGIN SELECT RAISE(ABORT, 'refused'); END`).Error; err != nil {
		t.Fatal(err)
	}

	googleAccount(t, "owner-sub", "owner@example.com")
	access, _, _, status, err := GoogleLoginService(ctx, &dto.GoogleLoginRequest{IDToken: "tok"})
	if status != http.StatusInternalServerError || err == nil || access != "" {
		t.Errorf("sign-in without a saved link: %d %v, want 500 and no token", status, err)
	}
}

func TestGoogleLoginService_EmailFollowsTheGoogleAccount(t *testing.T) {
	db := setupGoogleAuthTest(t, "test-web-client-id")
	ctx := context.Background()
	signIn := func(email string) (id int, stored string) {
		t.Helper()
		googleAccount(t, "owner-sub", email)
		_, _, client, _, err := GoogleLoginService(ctx, &dto.GoogleLoginRequest{IDToken: "tok"})
		if err != nil {
			t.Fatal(err)
		}
		db.Raw(`SELECT email FROM clients WHERE id = ?`, client.ID).Scan(&stored)
		return client.ID, stored
	}

	id, _ := signIn("first@example.com")
	if again, email := signIn("second@example.com"); again != id || email != "second@example.com" {
		t.Errorf("after the Google email changed: account %d with %s, want account %d with second@example.com", again, email, id)
	}

	// An email that belongs to another account stays there, however it was typed.
	other := testutil.SeedClient(t, db, "other")
	db.Exec(`UPDATE clients SET email = 'Taken@Example.com' WHERE id = ?`, other)
	if again, email := signIn("taken@example.com"); again != id || email != "second@example.com" {
		t.Errorf("with a taken email: account %d with %s, want account %d to keep second@example.com", again, email, id)
	}
}
