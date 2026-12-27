package db

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const connectBudget = 8 * time.Second // Catalyst wants the port bound in under 10s

func Connect(databaseURL string) (*gorm.DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), connectBudget)
	defer cancel()

	db, err := gorm.Open(postgres.New(postgres.Config{
		DSN:                  databaseURL,
		PreferSimpleProtocol: true, // safe behind a transaction-mode pooler
	}), &gorm.Config{
		TranslateError:         true,
		SkipDefaultTransaction: true,
		DisableAutomaticPing:   true, // pinged below, with a deadline
		Logger: logger.New(log.New(os.Stdout, "", log.LstdFlags), logger.Config{
			SlowThreshold:             100 * time.Millisecond,
			LogLevel:                  logger.Warn,
			ParameterizedQueries:      true, // never log values: they include emails and tokens
			IgnoreRecordNotFoundError: true,
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	maxOpen := envInt("DB_MAX_OPEN_CONNS", 10)
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(envInt("DB_MAX_IDLE_CONNS", maxOpen)) // equal: no connect/close churn
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	for {
		attempt, stop := context.WithTimeout(ctx, 3*time.Second)
		err = sqlDB.PingContext(attempt)
		stop()
		if err == nil {
			log.Printf("database connected (max open connections: %d)", maxOpen)
			return db, nil
		}
		select {
		case <-ctx.Done():
			_ = sqlDB.Close()
			return nil, fmt.Errorf("database not reachable within %s: %w", connectBudget, err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// LogPoolPressure logs, once per interval, when requests had to wait for a
// connection: the pool is too small or queries are stuck.
func LogPoolPressure(ctx context.Context, db *gorm.DB, interval time.Duration) {
	sqlDB, err := db.DB()
	if err != nil {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		last := sqlDB.Stats()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := sqlDB.Stats()
			if waits := now.WaitCount - last.WaitCount; waits > 0 {
				log.Printf("database pool: %d requests waited %s in total for a connection (in use %d of %d)",
					waits, (now.WaitDuration - last.WaitDuration).Round(time.Millisecond), now.InUse, now.MaxOpenConnections)
			}
			last = now
		}
	}()
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}
