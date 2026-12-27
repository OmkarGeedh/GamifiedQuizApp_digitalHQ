package services

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/cache"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/utils"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sync/errgroup"
	"google.golang.org/api/idtoken"
	"gorm.io/gorm"
)

var googleIDTokenValidator = idtoken.Validate

// errUseGoogle answers whoever tries the password of an account that signs in with Google.
var errUseGoogle = errors.New("this account uses Google Sign-In. Please continue with Google")

// acceptsPassword reports whether the account can be opened with its password. Once it is
// linked to Google it cannot: the email of a password sign-up is never checked, so the
// password may belong to someone who signed up with another person's email.
func acceptsPassword(client *models.Client) bool {
	return client.Password != "" && client.GoogleSub == nil
}

// -----------------------------------------------------------------------------
// LOGIN SERVICES
// -----------------------------------------------------------------------------

func LoginService(ctx context.Context, req *dto.LoginRequest) (string, string, *models.Client, int, error) {
	if req.Email == "" || req.Password == "" {
		return "", "", nil, http.StatusBadRequest, errors.New("email and password required")
	}

	// 1. Fetch client using repository layer
	clientRecord, err := repo.GetClientByEmail(ctx, req.Email)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", nil, http.StatusUnauthorized, errors.New("invalid email or password")
		}
		return "", "", nil, http.StatusInternalServerError, fmt.Errorf("database query error: %w", err)
	}

	// 2. Check allowed statuses
	if clientRecord.Status != "active" && clientRecord.Status != "pending" {
		return "", "", nil, http.StatusUnauthorized, errors.New("account not active or blocked")
	}

	// 3. Verify password
	if !acceptsPassword(clientRecord) {
		return "", "", nil, http.StatusUnauthorized, errUseGoogle
	}
	secret := ""
	if config.AppConfig != nil {
		secret = config.AppConfig.Server.PasswordSecret
	}
	combined := req.Password + secret

	if err := bcrypt.CompareHashAndPassword([]byte(clientRecord.Password), []byte(combined)); err != nil {
		return "", "", nil, http.StatusUnauthorized, errors.New("invalid email or password")
	}

	// 4. Generate JWT Tokens and persist refresh token
	accessStr, refreshStr, err := GenerateTokensForClient(ctx, clientRecord)
	if err != nil {
		return "", "", nil, http.StatusInternalServerError, err
	}

	log.Printf("[LOGIN] Client logged in successfully: ID=%d, Email=%s", clientRecord.ID, clientRecord.Email)

	return accessStr, refreshStr, clientRecord, http.StatusOK, nil
}

// GoogleLoginService verifies a Google Sign-In ID token against the configured
// Web OAuth client ID, signs in or creates the corresponding Client + Profile,
// and returns SkillVerse access & refresh JWTs. One email is one account: an account
// that signed up with a password and the same email becomes the Google player's, and
// that password and the sessions opened with it stop working.
func GoogleLoginService(ctx context.Context, req *dto.GoogleLoginRequest) (string, string, *models.Client, int, error) {
	if req == nil || strings.TrimSpace(req.IDToken) == "" {
		return "", "", nil, http.StatusBadRequest, errors.New("idToken is required")
	}

	var webClientID string
	if config.AppConfig != nil {
		webClientID = strings.TrimSpace(config.AppConfig.Server.GoogleWebClientID)
	}
	if webClientID == "" {
		return "", "", nil, http.StatusServiceUnavailable, errors.New("google sign-in is not configured on the server")
	}

	payload, err := googleIDTokenValidator(ctx, req.IDToken, webClientID)
	if err != nil || payload == nil {
		log.Printf("[GOOGLE_LOGIN] ID token validation failed: %v", err)
		return "", "", nil, http.StatusUnauthorized, errors.New("invalid or expired google id token")
	}

	emailVerified := isEmailVerifiedClaim(payload.Claims["email_verified"])
	emailRaw, _ := payload.Claims["email"].(string)
	email := strings.ToLower(strings.TrimSpace(emailRaw))
	if !emailVerified || email == "" {
		return "", "", nil, http.StatusUnauthorized, errors.New("google account email is not verified")
	}

	sub := strings.TrimSpace(payload.Subject)
	var clientRecord *models.Client
	if sub != "" {
		bySub, subErr := repo.GetClientByGoogleSub(ctx, sub)
		if subErr == nil && bySub != nil {
			clientRecord = bySub
			syncGoogleEmail(ctx, clientRecord, email)
		} else if !errors.Is(subErr, gorm.ErrRecordNotFound) {
			return "", "", nil, http.StatusInternalServerError, fmt.Errorf("database query error: %w", subErr)
		}
	}

	if clientRecord == nil {
		byEmail, emailErr := repo.GetClientByEmail(ctx, email)
		if emailErr == nil && byEmail != nil {
			clientRecord = byEmail
			if sub != "" && (clientRecord.GoogleSub == nil || *clientRecord.GoogleSub != sub) {
				// Without the link the old password would keep working, so do not sign in.
				if linkErr := repo.LinkClientGoogleSub(ctx, clientRecord.ID, sub); linkErr != nil {
					return "", "", nil, http.StatusInternalServerError, fmt.Errorf("failed to link google account: %w", linkErr)
				}
				clientRecord.GoogleSub = &sub
				clientRecord.AuthProvider = "google"
				_ = cache.Delete(ctx, cache.AuthClientKey(clientRecord.ID))
			}
		} else if !errors.Is(emailErr, gorm.ErrRecordNotFound) {
			return "", "", nil, http.StatusInternalServerError, fmt.Errorf("database query error: %w", emailErr)
		}
	}

	if clientRecord != nil {
		if clientRecord.Status != "active" && clientRecord.Status != "pending" {
			return "", "", nil, http.StatusUnauthorized, errors.New("account not active or blocked")
		}
		accessStr, refreshStr, tokenErr := GenerateTokensForClient(ctx, clientRecord)
		if tokenErr != nil {
			return "", "", nil, http.StatusInternalServerError, tokenErr
		}
		log.Printf("[GOOGLE_LOGIN] Existing client logged in: ID=%d, Email=%s", clientRecord.ID, clientRecord.Email)
		return accessStr, refreshStr, clientRecord, http.StatusOK, nil
	}

	// Create a new Client for first-time Google Sign-In users.
	nameRaw, _ := payload.Claims["name"].(string)
	baseUsername := normalizeGoogleBaseUsername(nameRaw, email)
	username, uErr := resolveUniqueGoogleUsername(ctx, baseUsername)
	if uErr != nil {
		return "", "", nil, http.StatusInternalServerError, fmt.Errorf("failed to reserve username: %w", uErr)
	}

	var googleSubPtr *string
	if sub != "" {
		googleSubPtr = &sub
	}
	newClient := models.Client{
		Username:     username,
		Email:        email,
		AuthProvider: "google",
		GoogleSub:    googleSubPtr,
		Status:       "active",
	}
	if err := repo.CreateClient(ctx, &newClient); err != nil {
		return "", "", nil, http.StatusInternalServerError, fmt.Errorf("failed to create client account: %w", err)
	}

	var (
		accessStr  string
		refreshStr string
	)
	gPost, gPostCtx := errgroup.WithContext(ctx)
	gPost.Go(func() error {
		_, pErr := GetOrCreateProfile(gPostCtx, newClient.ID)
		return pErr
	})
	gPost.Go(func() error {
		var tErr error
		accessStr, refreshStr, tErr = GenerateTokensForClient(gPostCtx, &newClient)
		return tErr
	})
	if err := gPost.Wait(); err != nil {
		return "", "", nil, http.StatusInternalServerError, fmt.Errorf("failed to complete google sign-in setup: %w", err)
	}

	log.Printf("[GOOGLE_LOGIN] New client created: ID=%d, Username=%s, Email=%s", newClient.ID, newClient.Username, newClient.Email)
	return accessStr, refreshStr, &newClient, http.StatusCreated, nil
}

// syncGoogleEmail gives the account the email its Google account has now, so that one
// email keeps leading to one account. An email that another account has stays there.
func syncGoogleEmail(ctx context.Context, client *models.Client, email string) {
	if strings.EqualFold(client.Email, email) {
		return
	}
	taken, err := repo.CheckEmailExists(ctx, email)
	if err == nil && !taken {
		err = repo.UpdateClientEmail(ctx, client.ID, email)
	}
	if err != nil || taken {
		log.Printf("[GOOGLE_LOGIN] Client %d keeps the old email (new one taken: %v, error: %v)", client.ID, taken, err)
		return
	}
	client.Email = email
	_ = cache.Delete(ctx, cache.AuthClientKey(client.ID))
	_ = cache.InvalidateCachedProfile(ctx, client.ID)
}

func isEmailVerifiedClaim(val any) bool {
	switch v := val.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func normalizeGoogleBaseUsername(nameRaw, email string) string {
	base := strings.TrimSpace(nameRaw)
	if len([]rune(base)) < 2 {
		localPart := strings.TrimSpace(strings.Split(email, "@")[0])
		if len([]rune(localPart)) >= 2 {
			base = localPart
		} else {
			base = "Player"
		}
	}
	runes := []rune(base)
	if len(runes) > 80 {
		base = strings.TrimSpace(string(runes[:80]))
	}
	return base
}

func resolveUniqueGoogleUsername(ctx context.Context, base string) (string, error) {
	candidate := base
	for i := 0; i < 6; i++ {
		exists, err := repo.CheckUsernameExists(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
		suffixBytes := make([]byte, 2)
		_, _ = rand.Read(suffixBytes)
		candidate = fmt.Sprintf("%s_%s", base, hex.EncodeToString(suffixBytes))
	}
	return fmt.Sprintf("%s_%d", base, time.Now().UnixNano()%100000), nil
}

// -----------------------------------------------------------------------------
// SESSION & TOKEN SERVICES
// -----------------------------------------------------------------------------

func LogoutClientService(ctx context.Context, clientID int, jti string, exp int64) (int, error) {
	err := repo.UpdateClientRefreshToken(ctx, clientID, nil)
	if err != nil {
		return http.StatusInternalServerError, fmt.Errorf("failed to clear refresh token in database: %w", err)
	}

	// Blacklist JTI in Redis until expiration
	if jti != "" && exp > 0 && config.RedisClient != nil {
		ttl := time.Until(time.Unix(exp, 0))
		if ttl > 0 {
			err = config.RedisClient.Set(ctx, "blacklist:"+jti, "revoked", ttl).Err()
			if err != nil {
				return http.StatusInternalServerError, fmt.Errorf("failed to blacklist token JTI: %w", err)
			}
		}
	}

	return http.StatusOK, nil
}

func RefreshTokenService(ctx context.Context, tokenStr string) (string, int, error) {
	if tokenStr == "" {
		return "", http.StatusBadRequest, errors.New("refresh token required")
	}

	jwtSecret := ""
	if config.AppConfig != nil {
		jwtSecret = config.AppConfig.Server.JWTSecret
	}

	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(jwtSecret), nil
	})
	if err != nil || !token.Valid {
		return "", http.StatusUnauthorized, errors.New("invalid or expired refresh token")
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return "", http.StatusUnauthorized, errors.New("invalid token payload")
	}

	clientIDVal, ok := claims["client_id"]
	if !ok {
		return "", http.StatusUnauthorized, errors.New("invalid token payload (client_id missing)")
	}
	clientID := int(clientIDVal.(float64))

	clientRecord, err := repo.GetClientByID(ctx, clientID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", http.StatusUnauthorized, errors.New("client not found")
		}
		return "", http.StatusInternalServerError, fmt.Errorf("failed to fetch client: %w", err)
	}

	if clientRecord.RefreshToken == nil || *clientRecord.RefreshToken != tokenStr {
		return "", http.StatusUnauthorized, errors.New("invalid session or refresh token. please log in again")
	}

	// A password login that was running while the account was linked to Google.
	if google, ok := claims["google"].(bool); ok && !google && clientRecord.GoogleSub != nil {
		return "", http.StatusUnauthorized, errUseGoogle
	}

	newAccessStr, err := signAccessToken(clientRecord, jwtSecret)
	if err != nil {
		return "", http.StatusInternalServerError, err
	}

	return newAccessStr, http.StatusOK, nil
}

func ClientVerifySessionService(ctx context.Context, clientID int) (*dto.ClientVerifySessionResponse, int, error) {
	clientRecord, err := repo.GetClientByID(ctx, clientID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &dto.ClientVerifySessionResponse{Active: false}, http.StatusOK, nil
		}
		return nil, http.StatusInternalServerError, fmt.Errorf("database query error: %w", err)
	}

	return &dto.ClientVerifySessionResponse{
		Active: true,
		Status: clientRecord.Status,
	}, http.StatusOK, nil
}

func ClientSessionService(ctx context.Context, clientID int) (*dto.ClientSessionResponse, int, error) {
	clientRecord, err := repo.GetClientByID(ctx, clientID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, http.StatusNotFound, errors.New("client not found")
		}
		return nil, http.StatusInternalServerError, fmt.Errorf("database query error: %w", err)
	}

	return &dto.ClientSessionResponse{
		ID:        clientRecord.ID,
		Username:  clientRecord.Username,
		Email:     clientRecord.Email,
		Phone:     clientRecord.Phone,
		Status:    clientRecord.Status,
		CreatedAt: clientRecord.CreatedAt,
		UpdatedAt: clientRecord.UpdatedAt,
	}, http.StatusOK, nil
}

// -----------------------------------------------------------------------------
// PASSWORD CHANGE STORAGE (Redis with In-Memory Fallback)
// -----------------------------------------------------------------------------

const (
	// passwordChangeTTL is how long a player has to confirm a password change.
	passwordChangeTTL = 2 * time.Minute
	// maxPasswordChangeAttempts is how many wrong codes cancel a password change.
	maxPasswordChangeAttempts = 5
)

// passwordChangeMem holds pending password changes when the server runs without Redis.
var passwordChangeMem = struct {
	sync.Mutex
	byClient map[int]dto.ChangePasswordStash
}{byClient: make(map[int]dto.ChangePasswordStash)}

func passwordChangeKey(clientID int) string {
	return "change-password:" + strconv.Itoa(clientID)
}

func storePasswordChange(ctx context.Context, clientID int, stash dto.ChangePasswordStash) error {
	if config.RedisClient != nil {
		data, err := json.Marshal(stash)
		if err != nil {
			return err
		}
		ttl := max(time.Until(stash.ExpiresAt), time.Second) // Redis keeps a key with TTL 0 forever
		return config.RedisClient.Set(ctx, passwordChangeKey(clientID), string(data), ttl).Err()
	}

	passwordChangeMem.Lock()
	defer passwordChangeMem.Unlock()
	now := time.Now()
	for id, pending := range passwordChangeMem.byClient {
		if now.After(pending.ExpiresAt) {
			delete(passwordChangeMem.byClient, id)
		}
	}
	passwordChangeMem.byClient[clientID] = stash
	return nil
}

// takePasswordChange removes the player's pending password change and returns it, so
// requests sent at the same time cannot try more codes than allowed. It reports false
// when there is none or when it has expired.
func takePasswordChange(ctx context.Context, clientID int) (dto.ChangePasswordStash, bool) {
	var stash dto.ChangePasswordStash
	if config.RedisClient != nil {
		data, err := config.RedisClient.GetDel(ctx, passwordChangeKey(clientID)).Bytes()
		if err != nil || json.Unmarshal(data, &stash) != nil {
			return dto.ChangePasswordStash{}, false
		}
	} else {
		passwordChangeMem.Lock()
		stash = passwordChangeMem.byClient[clientID]
		delete(passwordChangeMem.byClient, clientID)
		passwordChangeMem.Unlock()
	}
	return stash, stash.PasswordHash != "" && time.Now().Before(stash.ExpiresAt)
}

// -----------------------------------------------------------------------------
// PASSWORD CHANGE SERVICES
// -----------------------------------------------------------------------------

// ChangePasswordRequestService checks the old password and keeps the new one, hashed,
// until the player confirms with the code. The code is returned only outside
// production, as in SignupSendCodeService.
func ChangePasswordRequestService(ctx context.Context, clientID int, req *dto.ChangePasswordRequest) (string, int, error) {
	if req.OldPassword == "" || req.NewPassword == "" {
		return "", http.StatusBadRequest, errors.New("both oldPassword and newPassword are required")
	}

	clientRecord, err := repo.GetClientByID(ctx, clientID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", http.StatusNotFound, errors.New("client not found")
		}
		return "", http.StatusInternalServerError, fmt.Errorf("database error: %w", err)
	}

	if !acceptsPassword(clientRecord) {
		return "", http.StatusBadRequest, errUseGoogle
	}

	secret := ""
	if config.AppConfig != nil {
		secret = config.AppConfig.Server.PasswordSecret
	}
	combined := req.OldPassword + secret
	if err := bcrypt.CompareHashAndPassword([]byte(clientRecord.Password), []byte(combined)); err != nil {
		return "", http.StatusUnauthorized, errors.New("incorrect old password")
	}

	otpCode, err := utils.GenerateOtp(6)
	if err != nil {
		return "", http.StatusInternalServerError, errors.New("failed to generate verification OTP")
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword+secret), 12)
	if err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("failed to hash new password: %w", err)
	}

	stash := dto.ChangePasswordStash{OTP: otpCode, PasswordHash: string(hashed), ExpiresAt: time.Now().Add(passwordChangeTTL)}
	if err := storePasswordChange(ctx, clientID, stash); err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("failed to save verification details: %w", err)
	}

	// Log Change Password OTP prominently
	log.Printf("================================================================")
	log.Printf("[CHANGE PASSWORD OTP] Generated OTP: >>> %s <<< for Client ID: %d (Email: %s)", otpCode, clientID, clientRecord.Email)
	log.Printf("================================================================")

	if config.AppConfig != nil && config.AppConfig.IsProduction() {
		return "", http.StatusOK, nil
	}
	return otpCode, http.StatusOK, nil
}

// ChangePasswordVerifyService saves the new password once the player confirms with the
// code. A wrong code is a 400, not a 401: the app treats a 401 as an expired session and
// sends the request again, which would use up two tries.
func ChangePasswordVerifyService(ctx context.Context, clientID int, req *dto.ChangePasswordVerifyRequest) (int, error) {
	if req.OTP == "" {
		return http.StatusBadRequest, errors.New("OTP is required")
	}

	stash, ok := takePasswordChange(ctx, clientID)
	if !ok {
		return http.StatusBadRequest, errors.New("no OTP found or expired. Request password change first")
	}

	if subtle.ConstantTimeCompare([]byte(req.OTP), []byte(stash.OTP)) != 1 {
		stash.Attempts++
		if stash.Attempts >= maxPasswordChangeAttempts {
			return http.StatusBadRequest, errors.New("invalid OTP. Too many wrong tries, request password change again")
		}
		if err := storePasswordChange(ctx, clientID, stash); err != nil {
			return http.StatusInternalServerError, fmt.Errorf("failed to save verification details: %w", err)
		}
		return http.StatusBadRequest, errors.New("invalid OTP")
	}

	// Cancel the refresh token first, so nobody who signed in with the old password can
	// renew that session. Access tokens already issued work until they expire.
	if err := repo.UpdateClientRefreshToken(ctx, clientID, nil); err != nil {
		return http.StatusInternalServerError, fmt.Errorf("failed to clear refresh token in database: %w", err)
	}
	if err := repo.UpdateClientPassword(ctx, clientID, stash.PasswordHash); err != nil {
		return http.StatusInternalServerError, fmt.Errorf("failed to save new password to database: %w", err)
	}

	log.Printf("[CHANGE PASSWORD] Successfully updated password for Client ID: %d\n", clientID)

	return http.StatusOK, nil
}

// -----------------------------------------------------------------------------
// TOKEN GENERATION HELPER
// -----------------------------------------------------------------------------

// tokenClaims are the claims of access and refresh tokens. "google" says whether the
// account was linked to Google when the token was issued: linking it ends the sessions
// from before, see acceptsPassword.
func tokenClaims(client *models.Client, expiry time.Duration) jwt.MapClaims {
	return jwt.MapClaims{
		"client_id": client.ID,
		"email":     client.Email,
		"exp":       time.Now().Add(expiry).Unix(),
		"google":    client.GoogleSub != nil,
	}
}

// signAccessToken issues an access token. Only access tokens have a "jti": the auth
// middleware needs it to open the API, and logout revokes it.
func signAccessToken(client *models.Client, jwtSecret string) (string, error) {
	jti, err := utils.GenerateToken64()
	if err != nil {
		return "", fmt.Errorf("failed to generate token ID: %w", err)
	}
	expiry := 30 * 24 * time.Hour
	if config.AppConfig != nil && config.AppConfig.Server.JWTAccessTokenExpiry > 0 {
		expiry = config.AppConfig.Server.JWTAccessTokenExpiry
	}
	claims := tokenClaims(client, expiry)
	claims["jti"] = jti
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwtSecret))
	if err != nil {
		return "", fmt.Errorf("failed to sign access token: %w", err)
	}
	return signed, nil
}

func GenerateTokensForClient(ctx context.Context, clientRecord *models.Client) (string, string, error) {
	jwtSecret := ""
	if config.AppConfig != nil {
		jwtSecret = config.AppConfig.Server.JWTSecret
	}
	if jwtSecret == "" {
		return "", "", errors.New("JWT secret is not configured")
	}

	accessStr, err := signAccessToken(clientRecord, jwtSecret)
	if err != nil {
		return "", "", err
	}

	refreshExpiry := 180 * 24 * time.Hour
	if config.AppConfig != nil && config.AppConfig.Server.JWTRefreshTokenExpiry > 0 {
		refreshExpiry = config.AppConfig.Server.JWTRefreshTokenExpiry
	}

	refreshStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, tokenClaims(clientRecord, refreshExpiry)).SignedString([]byte(jwtSecret))
	if err != nil {
		return "", "", fmt.Errorf("failed to sign refresh token: %w", err)
	}

	// Persist active refresh token
	err = repo.UpdateClientRefreshToken(ctx, clientRecord.ID, &refreshStr)
	if err != nil {
		return "", "", fmt.Errorf("failed to save refresh token to database: %w", err)
	}

	return accessStr, refreshStr, nil
}
