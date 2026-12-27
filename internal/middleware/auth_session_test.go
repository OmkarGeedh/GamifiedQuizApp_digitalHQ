package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/middleware"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/services"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const sessionTestSecret = "session-test-secret"

// sessionFixture signs a player up with a password and returns their tokens, and a
// function that opens a protected route with a token and reports the status.
func sessionFixture(t *testing.T) (clientID int, access, refresh string, open func(string) int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	testutil.NewDB(t)
	prev := config.AppConfig
	config.AppConfig = &config.Config{Server: config.ServerConfig{JWTSecret: sessionTestSecret}}
	t.Cleanup(func() { config.AppConfig = prev })

	router := gin.New()
	router.GET("/protected", middleware.ClientAuthMiddleware, func(c *gin.Context) { c.Status(http.StatusOK) })
	open = func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	access, refresh, client, _, err := services.SignupDirectService(context.Background(),
		&dto.SignupSendCodeRequest{DisplayName: "Player", Email: "player@example.com", Password: "secret-pass"})
	if err != nil {
		t.Fatal(err)
	}
	if status := open(access); status != http.StatusOK {
		t.Fatalf("fresh access token: %d, want 200", status)
	}
	return client.ID, access, refresh, open
}

// A refresh token lasts 180 days and is cancelled by logout, a password change or a new
// login. If it opened the API by itself, cancelling it would change nothing.
func TestClientAuth_RefreshTokenDoesNotOpenTheAPI(t *testing.T) {
	_, _, refresh, open := sessionFixture(t)
	if status := open(refresh); status != http.StatusUnauthorized {
		t.Errorf("refresh token used as an access token: %d, want 401", status)
	}
}

// Whoever signed up with somebody else's email is out once the owner uses Google.
func TestClientAuth_LinkingGoogleEndsEarlierSessions(t *testing.T) {
	id, before, _, open := sessionFixture(t)
	ctx := context.Background()

	if err := repo.LinkClientGoogleSub(ctx, id, "owner-sub"); err != nil {
		t.Fatal(err)
	}
	if status := open(before); status != http.StatusUnauthorized {
		t.Errorf("token from before the link: %d, want 401", status)
	}

	owner, err := repo.GetClientByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	access, refresh, err := services.GenerateTokensForClient(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if status := open(access); status != http.StatusOK {
		t.Errorf("the owner's token: %d, want 200", status)
	}
	renewed, _, err := services.RefreshTokenService(ctx, refresh)
	if err != nil {
		t.Fatal(err)
	}
	if status := open(renewed); status != http.StatusOK {
		t.Errorf("the owner's renewed token: %d, want 200", status)
	}

	// Tokens issued by older versions do not say how the account signs in. They must keep
	// working, or this change would sign out everyone who already uses Google.
	old, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"client_id": id, "email": owner.Email, "exp": time.Now().Add(time.Hour).Unix(), "jti": "old-token",
	}).SignedString([]byte(sessionTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	if status := open(old); status != http.StatusOK {
		t.Errorf("token from an older version: %d, want 200", status)
	}
}
