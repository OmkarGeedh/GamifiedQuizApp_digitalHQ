package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/pages"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/routes"
	"github.com/gin-gonic/gin"
)

func setupTestEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	r.HandleMethodNotAllowed = true

	// Robust CORS Middleware matching main.go
	r.Use(func(c *gin.Context) {
		if len(c.Request.URL.Path) > 1 && strings.HasSuffix(c.Request.URL.Path, "/") {
			c.Request.URL.Path = strings.TrimRight(c.Request.URL.Path, "/")
		}

		origin := c.Request.Header.Get("Origin")
		if origin != "" {
			c.Writer.Header().Set("Access-Control-Allow-Origin", origin)
			c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
		} else {
			c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		}

		c.Writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS, HEAD")

		reqHeaders := c.Request.Header.Get("Access-Control-Request-Headers")
		if reqHeaders != "" {
			c.Writer.Header().Set("Access-Control-Allow-Headers", reqHeaders)
		} else {
			c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, Accept, Origin, Cache-Control, X-Requested-With, Sec-Ch-Ua, Sec-Ch-Ua-Mobile, Sec-Ch-Ua-Platform, Sec-Fetch-Dest, Sec-Fetch-Mode, Sec-Fetch-Site, User-Agent")
		}

		c.Writer.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Type, Authorization, X-Total-Count, Link")
		c.Writer.Header().Set("Access-Control-Max-Age", "86400")
		c.Writer.Header().Set("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers")

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusOK)
			return
		}

		c.Next()
	})

	healthHandler := func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "healthy"})
	}
	r.GET("/health", healthHandler)
	r.GET("/api/v1/health", healthHandler)

	routes.RegisterAuthRoutes(r)
	routes.RegisterProfileRoutes(r)
	routes.RegisterGameRoutes(r)
	routes.RegisterWalletRoutes(r)
	routes.RegisterSpinWheelRoutes(r)
	routes.RegisterDailyGoalsRoutes(r)
	routes.RegisterStreakRoutes(r)
	routes.RegisterAnalyticsRoutes(r)
	routes.RegisterLeaderboardRoutes(r)
	routes.RegisterBillingRoutes(r)
	routes.RegisterMonetizationRoutes(r)
	pages.Register(r) // privacy policy and account deletion pages for the Play listing

	r.NoMethod(func(c *gin.Context) {
		c.JSON(http.StatusMethodNotAllowed, gin.H{
			"success": false,
			"message": "Method not allowed",
		})
	})

	return r
}

func TestCORSPreflightOptions(t *testing.T) {
	router := setupTestEngine()

	req, _ := http.NewRequest(http.MethodOptions, "/api/v1/auth/login", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type,authorization,custom-header")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", w.Code)
	}

	if allowOrigin := w.Header().Get("Access-Control-Allow-Origin"); allowOrigin != "http://localhost:3000" {
		t.Errorf("expected Access-Control-Allow-Origin 'http://localhost:3000', got '%s'", allowOrigin)
	}

	if allowCreds := w.Header().Get("Access-Control-Allow-Credentials"); allowCreds != "true" {
		t.Errorf("expected Access-Control-Allow-Credentials 'true', got '%s'", allowCreds)
	}

	if allowHeaders := w.Header().Get("Access-Control-Allow-Headers"); allowHeaders != "content-type,authorization,custom-header" {
		t.Errorf("expected echoed Access-Control-Allow-Headers, got '%s'", allowHeaders)
	}
}

func TestRouteRegistrationBothPrefixes(t *testing.T) {
	router := setupTestEngine()

	// Test health endpoints
	for _, path := range []string{"/health", "/api/v1/health"} {
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Errorf("expected status 200 for %s, got %d", path, w.Code)
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Errorf("expected CORS origin header for %s", path)
		}
	}

	// Test auth endpoints match under both /auth and /api/v1/auth (not 404)
	for _, path := range []string{"/auth/login", "/api/v1/auth/login", "/auth/login/", "/auth/signup", "/api/v1/auth/signup", "/auth/google", "/api/v1/auth/google"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected route %s to exist (not 404), got 404", path)
		}
	}

	// Test sort-it-out completion endpoint exists under both /quiz and /api/v1/quiz (not 404)
	for _, path := range []string{"/quiz/sort-it-out/complete", "/api/v1/quiz/sort-it-out/complete", "/quiz/sudden-death/question", "/api/v1/quiz/sudden-death/answer", "/quiz/sudden-death/power-up", "/api/v1/quiz/sudden-death/power-up"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected route %s to exist (not 404), got 404", path)
		}
	}

	// Test match-the-following completion endpoint exists under both /quiz and /api/v1/quiz (not 404)
	for _, path := range []string{"/quiz/match-the-following/complete", "/api/v1/quiz/match-the-following/complete", "/daily-goals/claim", "/api/v1/daily-goals/claim", "/streak/claim", "/api/v1/streak/claim", "/streak/freeze", "/api/v1/streak/freeze", "/analytics/events", "/api/v1/analytics/events"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected route %s to exist (not 404), got 404", path)
		}
	}

	// Authenticated GET endpoints exist under both prefixes and reject anonymous calls with 401
	for _, path := range []string{"/leaderboard", "/api/v1/leaderboard", "/subjects", "/api/v1/subjects", "/daily-goals", "/api/v1/daily-goals", "/streak", "/api/v1/streak", "/billing/products", "/api/v1/billing/products", "/billing/account-id", "/api/v1/billing/account-id", "/billing/subscription", "/api/v1/billing/subscription", "/billing/entitlements", "/api/v1/billing/entitlements", "/ads/config", "/api/v1/ads/config", "/power-ups", "/api/v1/power-ups", "/ads/rewards/00000000-0000-0000-0000-000000000000", "/api/v1/ads/rewards/00000000-0000-0000-0000-000000000000"} {
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected route %s to exist (not 404), got 404", path)
		}
		// Since it requires authentication, it should respond with 401 Unauthorized
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected status 401 Unauthorized for unauthenticated %s, got %d", path, w.Code)
		}
	}

	// Public pages for the Play listing (privacy policy, account deletion).
	for _, path := range []string{"/privacy", "/api/v1/privacy", "/account-deletion", "/api/v1/account-deletion"} {
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected public page %s to return 200, got %d", path, w.Code)
		}
	}

	// Account deletion needs a signed-in player under both prefixes.
	for _, path := range []string{"/profile/delete", "/api/v1/profile/delete"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{"password":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401 for unauthenticated %s, got %d", path, w.Code)
		}
	}

	// Removed on purpose: the password reset handed its token to anyone who asked,
	// and no client ever used either feature. They must not come back by accident.
	for _, removed := range []struct{ method, path string }{
		{http.MethodPost, "/auth/forgot-password"},
		{http.MethodPost, "/auth/forgot-password/verify"},
		{http.MethodPost, "/auth/forgot-password/reset"},
		{http.MethodGet, "/quiz/history"},
	} {
		for _, prefix := range []string{"", "/api/v1"} {
			req, _ := http.NewRequest(removed.method, prefix+removed.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusNotFound {
				t.Errorf("expected removed route %s %s to return 404, got %d", removed.method, prefix+removed.path, w.Code)
			}
		}
	}

	// AdMob's signed callback has no player session: it exists under both
	// prefixes and refuses unsigned requests (400/503, never 404 or 200).
	for _, path := range []string{"/ads/ssv", "/api/v1/ads/ssv"} {
		req, _ := http.NewRequest(http.MethodGet, path+"?transaction_id=x", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound || w.Code == http.StatusOK {
			t.Errorf("unsigned SSV callback to %s: got %d", path, w.Code)
		}
	}

	// Purchase verification, ad rewards and Pass claims need a signed-in player under both prefixes.
	for _, path := range []string{"/billing/verify", "/api/v1/billing/verify", "/ads/rewards", "/api/v1/ads/rewards", "/pass/monthly-gems", "/api/v1/pass/monthly-gems"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401 for unauthenticated %s, got %d", path, w.Code)
		}
	}

	// The Pub/Sub push endpoint exists under both prefixes and never accepts an
	// unauthenticated push (401, or 503 when billing is not configured).
	for _, path := range []string{"/billing/rtdn", "/api/v1/billing/rtdn"} {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusServiceUnavailable {
			t.Errorf("expected 401/503 for unauthenticated push to %s, got %d", path, w.Code)
		}
	}

	// Test WebSocket game endpoints exist and are authenticated (not 404, returns 401 unauth)
	for _, path := range []string{"/ws/game", "/api/v1/ws/game", "/ws", "/api/v1/ws"} {
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected WebSocket route %s to exist (not 404), got 404", path)
		}
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected status 401 Unauthorized for unauthenticated %s, got %d", path, w.Code)
		}
	}

	// Test WebSocket diagnostic echo endpoints exist and are unauthenticated (not 404, not 401)
	for _, path := range []string{"/ws/echo", "/api/v1/ws/echo", "/ws/ping", "/api/v1/ws/ping"} {
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code == http.StatusNotFound {
			t.Errorf("expected WebSocket echo route %s to exist (not 404), got 404", path)
		}
		if w.Code == http.StatusUnauthorized {
			t.Errorf("expected WebSocket echo route %s to be unauthenticated, got 401", path)
		}
	}
}

func TestMethodNotAllowedReturns405(t *testing.T) {
	router := setupTestEngine()

	// GET on POST-only route /auth/login
	req, _ := http.NewRequest(http.MethodGet, "/auth/login", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected status 405 Method Not Allowed, got %d", w.Code)
	}
}
