package services

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/testutil"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

func TestDeleteAccount_NeedsThePasswordAndDeletesOnce(t *testing.T) {
	db := testutil.NewDB(t)
	id := testutil.SeedClient(t, db, "leaver")
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	db.Exec(`UPDATE clients SET password = ? WHERE id = ?`, string(hash), id)
	ctx := context.Background()
	exists := func() bool {
		var n int
		db.Raw(`SELECT COUNT(*) FROM clients WHERE id = ?`, id).Scan(&n)
		return n == 1
	}

	if status, _ := DeleteAccount(ctx, id, "", 0, &dto.DeleteAccountRequestDTO{}); status != http.StatusBadRequest {
		t.Errorf("no password: %d, want 400", status)
	}
	if status, _ := DeleteAccount(ctx, id, "", 0, &dto.DeleteAccountRequestDTO{Password: "wrong"}); status != http.StatusForbidden || !exists() {
		t.Fatalf("wrong password: %d, account kept: %v", status, exists())
	}
	if status, err := DeleteAccount(ctx, id, "", 0, &dto.DeleteAccountRequestDTO{Password: "correct horse"}); status != http.StatusOK || err != nil || exists() {
		t.Fatalf("delete: %d %v, still exists: %v", status, err, exists())
	}
	if status, _ := DeleteAccount(ctx, id, "", 0, &dto.DeleteAccountRequestDTO{Password: "correct horse"}); status != http.StatusNotFound {
		t.Errorf("second delete: %d, want 404", status)
	}
}

// passwordChangeFixture seeds a player whose password is "old-password" on a server
// without Redis, running in env.
func passwordChangeFixture(t *testing.T, env string) (id int, passwordIs func(string) bool) {
	t.Helper()
	db := testutil.NewDB(t)
	prevCfg, prevRedis := config.AppConfig, config.RedisClient
	config.AppConfig = &config.Config{Server: config.ServerConfig{Env: env, PasswordSecret: "pepper"}}
	config.RedisClient = nil
	t.Cleanup(func() { config.AppConfig, config.RedisClient = prevCfg, prevRedis })

	id = testutil.SeedClient(t, db, "changer")
	hash, _ := bcrypt.GenerateFromPassword([]byte("old-password"+"pepper"), bcrypt.MinCost)
	db.Exec(`UPDATE clients SET password = ? WHERE id = ?`, string(hash), id)
	return id, func(password string) bool {
		var stored string
		db.Raw(`SELECT password FROM clients WHERE id = ?`, id).Scan(&stored)
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(password+"pepper")) == nil
	}
}

// inMemoryAndRedis runs test without Redis and, when REDIS_ADDR names a local one, with it.
// test calls its second argument after the fixture, which switches Redis off.
func inMemoryAndRedis(t *testing.T, test func(t *testing.T, connect func())) {
	t.Run("memory", func(t *testing.T) { test(t, func() {}) })
	t.Run("redis", func(t *testing.T) {
		addr := os.Getenv("REDIS_ADDR")
		if addr == "" {
			t.Skip("set REDIS_ADDR to a local Redis to run")
		}
		test(t, func() {
			rdb := redis.NewClient(&redis.Options{Addr: addr, DB: 14})
			config.RedisClient = rdb
			t.Cleanup(func() { _ = rdb.Close() })
		})
	})
}

// pendingChange looks at the player's pending password change without using it up.
func pendingChange(id int) (stash dto.ChangePasswordStash) {
	if config.RedisClient != nil {
		data, _ := config.RedisClient.Get(context.Background(), passwordChangeKey(id)).Bytes()
		_ = json.Unmarshal(data, &stash)
		return stash
	}
	passwordChangeMem.Lock()
	defer passwordChangeMem.Unlock()
	return passwordChangeMem.byClient[id]
}

func TestChangePassword_WorksOnceWithoutRedisAndKeepsOnlyAHash(t *testing.T) {
	id, passwordIs := passwordChangeFixture(t, "test")
	ctx := context.Background()
	verify := func(code string) int {
		status, _ := ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: code})
		return status
	}

	if status := verify("123456"); status != http.StatusBadRequest {
		t.Errorf("verify before a request: %d, want 400", status)
	}
	code, status, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: "new-password"})
	if status != http.StatusOK || err != nil || code == "" {
		t.Fatalf("request: %d %v, code returned: %v", status, err, code != "")
	}
	stash := pendingChange(id)
	if bcrypt.CompareHashAndPassword([]byte(stash.PasswordHash), []byte("new-password"+"pepper")) != nil {
		t.Errorf("stash %+v does not hold a hash of the new password", stash)
	}

	if status := verify("wrong"); status != http.StatusBadRequest || !passwordIs("old-password") {
		t.Errorf("wrong code: %d, want 400 and the old password kept", status)
	}
	if status := verify(code); status != http.StatusOK || !passwordIs("new-password") {
		t.Errorf("right code: %d, want 200 and the new password saved", status)
	}
	if status := verify(code); status != http.StatusBadRequest {
		t.Errorf("same code again: %d, want 400", status)
	}
}

// A 6-digit code is only safe when it cannot be guessed for as long as it is valid.
func TestChangePassword_FiveWrongCodesCancelIt(t *testing.T) {
	inMemoryAndRedis(t, func(t *testing.T, connect func()) {
		id, passwordIs := passwordChangeFixture(t, "test")
		connect()
		ctx := context.Background()
		verify := func(code string) int {
			status, _ := ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: code})
			return status
		}
		request := func(newPassword string) string {
			t.Helper()
			code, _, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: newPassword})
			if err != nil {
				t.Fatal(err)
			}
			return code
		}

		code := request("new-password")
		expires := pendingChange(id).ExpiresAt
		for try := 1; try <= 5; try++ {
			if status := verify("wrong"); status != http.StatusBadRequest {
				t.Errorf("wrong code %d: %d, want 400", try, status)
			}
			if try == 4 && !pendingChange(id).ExpiresAt.Equal(expires) {
				t.Error("a wrong code changed how long the right one is valid")
			}
		}
		if status := verify(code); status != http.StatusBadRequest || !passwordIs("old-password") {
			t.Errorf("right code after 5 wrong ones: %d, want 400 and the old password kept", status)
		}

		code = request("new-password")
		for range 4 {
			verify("wrong")
		}
		if status := verify(code); status != http.StatusOK || !passwordIs("new-password") {
			t.Errorf("right code after 4 wrong ones: %d, want 200 and the new password saved", status)
		}
	})
}

// Sending many guesses at the same time must not get around the limit.
func TestChangePassword_ParallelGuessesCountToo(t *testing.T) {
	inMemoryAndRedis(t, func(t *testing.T, connect func()) {
		id, _ := passwordChangeFixture(t, "test")
		connect()
		ctx := context.Background()
		if _, _, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: "new-password"}); err != nil {
			t.Fatal(err)
		}
		var tried atomic.Int32
		var wg sync.WaitGroup
		for range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: "wrong"}); err != nil && strings.HasPrefix(err.Error(), "invalid OTP") {
					tried.Add(1)
				}
			}()
		}
		wg.Wait()
		if n := tried.Load(); n < 1 || n > 5 {
			t.Errorf("%d of 100 parallel guesses were compared with the code, want 1 to 5", n)
		}
	})
}

func TestChangePassword_CancelsTheRefreshToken(t *testing.T) {
	id, _ := passwordChangeFixture(t, "test")
	config.AppConfig.Server.JWTSecret = "test-secret"
	ctx := context.Background()

	// Someone who knows the old password is signed in.
	client, err := repo.GetClientByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, refreshToken, err := GenerateTokensForClient(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() int {
		_, status, _ := RefreshTokenService(ctx, refreshToken)
		return status
	}

	code, _, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: "new-password"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: "wrong"})
	if status := refresh(); status != http.StatusOK {
		t.Fatalf("refresh before the password has changed: %d, want 200", status)
	}

	if status, err := ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: code}); status != http.StatusOK {
		t.Fatalf("change: %d %v", status, err)
	}
	if status := refresh(); status != http.StatusUnauthorized {
		t.Errorf("refresh after the password has changed: %d, want 401", status)
	}
}

func TestChangePassword_CodeExpires(t *testing.T) {
	id, passwordIs := passwordChangeFixture(t, "test")
	ctx := context.Background()
	code, _, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: "new-password"})
	if err != nil {
		t.Fatal(err)
	}
	passwordChangeMem.Lock()
	pending := passwordChangeMem.byClient[id]
	pending.ExpiresAt = time.Now().Add(-time.Second)
	passwordChangeMem.byClient[id] = pending
	passwordChangeMem.Unlock()

	status, _ := ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: code})
	if status != http.StatusBadRequest || !passwordIs("old-password") {
		t.Errorf("expired code: %d, want 400 and the old password kept", status)
	}
}

func TestChangePassword_ProductionDoesNotReturnTheCode(t *testing.T) {
	id, passwordIs := passwordChangeFixture(t, "production")
	ctx := context.Background()
	code, status, err := ChangePasswordRequestService(ctx, id, &dto.ChangePasswordRequest{OldPassword: "old-password", NewPassword: "new-password"})
	if status != http.StatusOK || err != nil || code != "" {
		t.Fatalf("request: %d %v, code returned: %v", status, err, code != "")
	}
	status, err = ChangePasswordVerifyService(ctx, id, &dto.ChangePasswordVerifyRequest{OTP: pendingChange(id).OTP})
	if status != http.StatusOK || err != nil || !passwordIs("new-password") {
		t.Errorf("verify: %d %v, want 200 and the new password saved", status, err)
	}
}

func TestAdsConfig_ChestOddsAreDisclosedAndAddUp(t *testing.T) {
	a := newAdsFixture(t)
	cfg, _, err := GetAdsConfig(context.Background(), a.alice)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, o := range cfg.ChestOdds {
		total += o.Percent
	}
	if len(cfg.ChestOdds) != len(AdChestPrizes) || total < 99.999 || total > 100.001 {
		t.Errorf("chest odds %+v add up to %v, want 100", cfg.ChestOdds, total)
	}
}
