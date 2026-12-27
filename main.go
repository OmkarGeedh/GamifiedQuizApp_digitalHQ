package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/config"
	db "github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/database"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/middleware"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/pages"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/routes"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/services"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/ws"
	"github.com/gin-gonic/gin"
)

func main() {
	log.Println("Starting Gamified Quiz App Server...")

	// 1. Load environment configuration
	if err := config.LoadEnv(); err != nil {
		log.Printf("Warning loading .env: %v\n", err)
	}
	// Production must not run with the public fallback secrets from this repo.
	// This only warns (loudly, on every start): refusing to start took the
	// API down while Catalyst still had an unsafe JWT_SECRET. Set a private
	// JWT_SECRET (32+ characters) in Catalyst to clear the warning.
	if config.AppConfig.IsProduction() {
		critical, warnings := config.AppConfig.ProductionSecretProblems()
		for _, w := range append(critical, warnings...) {
			log.Printf("SECURITY WARNING: %s", w)
		}
		if len(critical) > 0 {
			log.Printf("SECURITY WARNING: login tokens can be forged until this is fixed: %s", strings.Join(critical, "; "))
		}
	}
	ws.InitPlatformTiming()
	log.Printf("WebSocket timings initialized for platform '%s' (PingInterval: %v, PongWait: %v, TCPKeepAlive: %v)\n",
		ws.CurrentPlatform, ws.PingInterval, ws.PongWait, ws.TCPKeepAlive)

	// 2. Connect to Redis and PostgreSQL at the same time: Catalyst wants the port
	// bound in under 10s, and one after the other could take longer than that.
	redisReady := make(chan struct{})
	go func() {
		defer close(redisReady)
		redisClient, err := db.ConnectRedis(config.AppConfig.Redis.Endpoint(), config.AppConfig.Redis.Password, config.AppConfig.Redis.DB)
		if err != nil {
			log.Printf("Warning: Redis connection failed: %v (falling back to memory-only where applicable)\n", err)
			return
		}
		config.RedisClient = redisClient
	}()

	pgDB, err := db.Connect(config.AppConfig.Database.ConnectionString())
	if err != nil {
		log.Fatalf("Fatal: Database connection failed: %v\n", err)
	}
	config.DB = pgDB
	if sqlDB, err := pgDB.DB(); err == nil {
		defer sqlDB.Close()
	}
	db.LogPoolPressure(context.Background(), pgDB, time.Minute)

	// 3. Everything below may use Redis, so wait for the attempt to finish.
	<-redisReady
	if config.RedisClient != nil {
		defer config.RedisClient.Close()
	}

	// 4. Setup Gin Engine
	if config.AppConfig != nil && config.AppConfig.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	} else if os.Getenv("ENV") == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	r := gin.Default()
	r.Use(middleware.RequestTimeout(10*time.Second, 25*time.Second))
	r.HandleMethodNotAllowed = true

	// Robust CORS Middleware
	r.Use(func(c *gin.Context) {
		// Clean trailing slashes (except root "/") to prevent 301/307 redirects from dropping CORS headers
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

		// Echo requested headers if provided, otherwise provide a broad set of allowed headers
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

	// Health and Root endpoints (supporting both root and /api/v1 prefixes)
	healthHandler := func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":  "healthy",
			"service": "gamified-quiz-app",
		})
	}
	r.GET("/health", healthHandler)
	r.GET("/api/v1/health", healthHandler)

	r.GET("/", func(c *gin.Context) {
		c.String(http.StatusOK, "Gamified Quiz App API is running with Gin! 🚀")
	})

	// 5. Register Routes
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

	// 5b. Free old in-memory game sessions every minute (only used without Redis)
	services.StartSessionTTLSweeper(context.Background(), 1*time.Minute)

	// 5c. Google Play Billing: report config (never secrets) and start the hourly
	// reconciliation sweeper (no-op while billing is not configured).
	services.LogBillingStatus()
	services.StartBillingSweeper(context.Background(), time.Hour)
	// 5d. Rewarded ads: expire unfinished ad rewards every 15 minutes.
	services.StartMonetizationSweeper(context.Background(), 15*time.Minute)

	// Fallback 404 handler with JSON response
	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": fmt.Sprintf("Path '%s' not found", c.Request.URL.Path),
		})
	})

	// Fallback 405 Method Not Allowed handler with JSON response
	r.NoMethod(func(c *gin.Context) {
		c.JSON(http.StatusMethodNotAllowed, gin.H{
			"success": false,
			"message": fmt.Sprintf("Method %s not allowed on '%s'", c.Request.Method, c.Request.URL.Path),
		})
	})

	// 6. Start Server with Graceful Shutdown
	port := os.Getenv("X_ZOHO_CATALYST_LISTEN_PORT")
	if port == "" {
		port = os.Getenv("X_ZOHO_CATALYST_APPSAIL_PORT")
	}
	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		port = "8080"
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("HTTP server listening on port :%s\n", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed to start: %v\n", err)
		}
	}()

	// Wait for OS interrupt or SIGTERM (sent by Docker / Catalyst when scaling or restarting)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	sig := <-quit
	log.Printf("Received signal %v. Initiating graceful shutdown...\n", sig)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Server shutdown forced with error: %v\n", err)
	} else {
		log.Println("Server exited cleanly.")
	}
	// Answers still being stored need the pool, which closes when main returns.
	drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if left := repo.DrainAnswerWrites(drainCtx); left > 0 {
		log.Printf("shutdown: %d answers were not stored\n", left)
	}
}
