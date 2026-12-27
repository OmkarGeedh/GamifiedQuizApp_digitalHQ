package middleware

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/utils"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/utils/response"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"
)

// clientAuthCacheTTL bounds how long a cached active-client check is trusted.
const clientAuthCacheTTL = time.Minute

type ClientClaims struct {
	ID       int     `gorm:"column:id" db:"id" json:"id"`
	Username string  `gorm:"column:username" db:"username" json:"username"`
	Email    string  `gorm:"column:email" db:"email" json:"email"`
	Status   string  `gorm:"column:status" db:"status" json:"status"`
	Phone    *string `gorm:"column:phone" db:"phone" json:"phone,omitempty"`
	// GoogleLinked is true once the player has signed in with Google.
	GoogleLinked bool `gorm:"column:google_linked" db:"google_linked" json:"google_linked"`
}

// GetAuthenticatedClientID retrieves the authenticated client's ID from gin.Context
func GetAuthenticatedClientID(c *gin.Context) (int, bool) {
	val, exists := c.Get("client_id")
	if !exists {
		return 0, false
	}
	id, ok := val.(int)
	return id, ok
}

// ClearClientAuthCookies clears client JWT cookies
func ClearClientAuthCookies(c *gin.Context) {
	utils.ClearClientAuthCookies(c)
}

// ClientAuthMiddleware verifies JWT from cookie or Authorization header for clients
func ClientAuthMiddleware(c *gin.Context) {
	// Try the client cookie first, then support bearer or raw Authorization tokens.
	tokenStr, _ := c.Cookie("clientAccessToken")
	if tokenStr == "" {
		authHeader := c.GetHeader("Authorization")
		if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			tokenStr = strings.TrimSpace(authHeader[7:])
		} else if authHeader != "" {
			tokenStr = authHeader
		}
	}
	if tokenStr == "" {
		tokenStr = c.Query("token")
	}
	if tokenStr == "" {
		tokenStr = c.Query("access_token")
	}
	if tokenStr == "" {
		tokenStr = c.Query("accessToken")
	}
	if tokenStr == "" {
		tokenStr = c.Query("auth_token")
	}
	if tokenStr == "" {
		tokenStr = c.Query("authToken")
	}
	if tokenStr == "" {
		tokenStr = c.Query("jwt")
	}
	if tokenStr == "" {
		// Fallback for browser WebSocket clients passing token in Sec-WebSocket-Protocol
		if proto := c.GetHeader("Sec-WebSocket-Protocol"); proto != "" {
			parts := strings.Split(proto, ",")
			for _, part := range parts {
				trimmed := strings.TrimSpace(part)
				if strings.EqualFold(trimmed, "bearer") ||
					strings.EqualFold(trimmed, "access_token") ||
					strings.EqualFold(trimmed, "token") ||
					strings.EqualFold(trimmed, "jwt") {
					continue
				}
				if len(trimmed) > 0 {
					tokenStr = trimmed
					break
				}
			}
		}
	}

	if tokenStr == "" {
		// No token provided
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Unauthorized request")
		return
	}

	// 2. Verify token
	secret := ""
	if config.AppConfig != nil {
		secret = config.AppConfig.Server.JWTSecret
	}
	if secret == "" {
		secret = os.Getenv("JWT_SECRET")
	}

	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil || !token.Valid {
		ClearClientAuthCookies(c)
		if err != nil {
			response.Error(c, http.StatusUnauthorized, fmt.Sprintf("Invalid or expired access token: %v", err))
			return
		}
		response.Error(c, http.StatusUnauthorized, "Invalid or expired access token")
		return
	}

	// 3. Extract claims
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Invalid token payload")
		return
	}

	// Only access tokens have a jti. A refresh token must not open the API: it lasts much
	// longer, and logout or a new password could not stop it.
	jtiVal, _ := claims["jti"].(string)
	if jtiVal == "" {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Invalid token payload (not an access token)")
		return
	}
	expVal, _ := claims["exp"].(float64)

	clientIDVal, ok := claims["client_id"]
	if !ok || clientIDVal == nil {
		clientIDVal, ok = claims["id"]
	}
	if !ok || clientIDVal == nil {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Invalid token payload (client_id missing)")
		return
	}
	clientIDFloat, ok := clientIDVal.(float64)
	if !ok {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Invalid token payload (client_id invalid)")
		return
	}
	clientID := int(clientIDFloat)

	// Concurrently check token blacklist in Redis and client active status in PostgreSQL
	var (
		client        ClientClaims
		isBlacklisted bool
		dbErr         error
		wg            sync.WaitGroup
	)
	client.ID = clientID

	if config.RedisClient != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			count, err := config.RedisClient.Exists(c.Request.Context(), "blacklist:"+jtiVal).Result()
			if err == nil && count > 0 {
				isBlacklisted = true
			}
		}()
	}

	// The active-client check is cached in Redis for clientAuthCacheTTL so gameplay
	// requests skip the PostgreSQL round trip; a blocked/deleted player is locked out
	// within that window. Without Redis every request checks PostgreSQL.
	if config.DB != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := c.Request.Context()
			cacheKey := cache.AuthClientKey(clientID)
			if cache.GetJSON(ctx, cacheKey, &client) {
				return
			}
			dbErr = config.DB.WithContext(ctx).
				Table("clients").
				Select("id, username, email, status, phone, google_sub IS NOT NULL AS google_linked").
				Where("id = ? AND status != ?", clientID, "deleted").
				Limit(1).
				Take(&client).Error
			if dbErr == nil {
				_ = cache.SetJSON(ctx, cacheKey, client, clientAuthCacheTTL)
			}
		}()
	}

	wg.Wait()

	if isBlacklisted {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Token is revoked (logged out)")
		return
	}

	if dbErr != nil && !errors.Is(dbErr, gorm.ErrRecordNotFound) {
		// The database is slow or down: the token may be fine, so keep the session.
		log.Printf("auth: client %d lookup failed: %v", clientID, dbErr)
		response.Error(c, http.StatusServiceUnavailable, "Service temporarily unavailable")
		return
	}
	if dbErr != nil {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "Invalid or inactive client")
		return
	}

	// Once the account is linked to Google, sessions opened with its password end: that
	// password may be from someone who signed up with the owner's email. Tokens from
	// before the "google" claim existed stay valid until they expire.
	if google, ok := claims["google"].(bool); ok && !google && client.GoogleLinked {
		ClearClientAuthCookies(c)
		response.Error(c, http.StatusUnauthorized, "This account now uses Google Sign-In. Please continue with Google")
		return
	}

	// 5. Attach client to context
	c.Set("client_id", client.ID)
	c.Set("client", client)
	c.Set("jti", jtiVal)
	c.Set("exp", expVal)

	// 6. Continue
	c.Next()
}
