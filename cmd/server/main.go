package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	gosentry "github.com/getsentry/sentry-go"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/handlers"
	"github.com/opencrr/communityrapidresponse.net/internal/logging"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

// Retention ages for the governance worker's purge jobs.
const (
	groupHistoryRetention    = 365 * 24 * time.Hour // history of deleted groups
	operatorRequestRetention = 90 * 24 * time.Hour  // closed operator requests
	proposalRetention        = 365 * 24 * time.Hour // closed group proposals
)

// version is set at build time via -ldflags "-X main.version=..."
// See deploy/digitalocean/scripts/build-linux.sh
var version = "dev"

// CSPDirectives defines the Content-Security-Policy for the application.
// Keep in sync with nginx.conf and nginx.test.conf.
// NOTE: script-src has NO 'unsafe-inline' (inline scripts externalized to config.js / env-banner.js).
// style-src retains 'unsafe-inline' because Mapbox GL JS sets inline styles at runtime.
const CSPDirectives = "default-src 'self'; " +
	"script-src 'self' https://api.mapbox.com; " +
	"style-src 'self' https://api.mapbox.com 'unsafe-inline'; " +
	"img-src 'self' data: blob: https://api.mapbox.com; " +
	"connect-src 'self' https://api.mapbox.com https://events.mapbox.com; " +
	"form-action 'self'; " +
	"worker-src blob:; " +
	"child-src blob:; " +
	"object-src 'none'; " +
	"base-uri 'self'; " +
	"frame-ancestors 'none'"

func main() {
	// Load configuration
	cfg := config.Load()

	// Initialize structured logging early (before any slog calls)
	logging.Init(cfg.Log.Format, cfg.Log.Level)

	slog.Info("starting community rapid response", "version", version)

	// Use build-embedded version as Sentry release if not overridden by env var
	if cfg.Sentry.Release == "" {
		cfg.Sentry.Release = version
	}

	// Validate configuration for the current environment
	if err := cfg.Validate(); err != nil {
		log.Fatalf("Configuration error:\n  - %v", err)
	}
	slog.Info("configuration loaded", "environment", cfg.Env)

	if !cfg.MFA.Required {
		slog.Warn("mfa is disabled, should only be used in development", "mfa_required", false)
	}

	// Initialize Sentry error tracking
	if err := appSentry.Init(&cfg.Sentry); err != nil {
		log.Fatalf("Failed to initialize Sentry: %v", err)
	}
	defer gosentry.Flush(2 * time.Second)

	// Connect to database
	db, err := database.New(&cfg.Database)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer func() { _ = db.Close() }()

	slog.Info("connected to database")

	// Initialize repositories
	userRepo := database.NewUserRepository(db)
	regionRepo := database.NewRegionRepository(db)
	verificationRepo := database.NewVerificationRepository(db)
	signalGroupRepo := database.NewSignalGroupRepository(db)
	encryptedSecretRepo := database.NewEncryptedSecretRepository(db)
	secretUpdateProposalRepo := database.NewSecretUpdateProposalRepository(db)
	auditRepo := database.NewAuditRepository(db)


	// Encryption key repository
	encryptionKeyRepo := database.NewEncryptionKeyRepository(db)

	// School repositories
	schoolRepo := database.NewSchoolRepository(db)
	districtRepo := database.NewSchoolDistrictRepository(db)

	// Start audit log cleanup worker (runs every 24 hours, retains 90 days)
	auditRepo.StartCleanupWorker(context.Background(), 24*time.Hour, 90*24*time.Hour)

	// Start orphaned group ban cleanup worker (runs every 24 hours)
	userRepo.StartOrphanedGroupBanCleanupWorker(context.Background(), 24*time.Hour, time.Duration(cfg.GroupBan.OrphanRetentionDays)*24*time.Hour)

	// Start verification request cleanup worker (runs every 24 hours, deletes requests older than 31 days)
	verificationRepo.StartCleanupWorker(context.Background(), 24*time.Hour, 31*24*time.Hour)

	// Start superuser key revocation worker (deletes wrapped keys held by superusers)
	encryptedSecretRepo.StartSuperuserKeyRevocationWorker(context.Background(), cfg.KeyRevoke.Interval, auditRepo)

	// Start secret proposal expiration worker (runs every hour)
	secretUpdateProposalRepo.StartExpirationWorker(context.Background(), time.Hour)

	// Initialize services
	// allowMock is only true for non-production environments
	allowMock := cfg.Env != config.EnvProduction
	mailService, err := services.NewMailService(cfg, allowMock)
	if err != nil {
		log.Fatalf("Failed to initialize mail service: %v", err)
	}
	mapboxService := services.NewMapboxService(&cfg.Mapbox)

	// Initialize MFA service only if MFA is required
	var mfaService *services.MFAService
	if cfg.MFA.Required {
		var err error
		mfaService, err = services.NewMFAService(&cfg.MFA)
		if err != nil {
			log.Fatalf("Failed to initialize MFA service: %v", err)
		}
	}

	// Configure trusted proxies for IP extraction (must happen before rate limiter use)
	middleware.SetTrustedProxies(cfg.RateLimit.TrustedProxies)

	// Initialize rate limiter
	var rateLimiter services.RateLimiter
	var rateLimitConfig *handlers.RateLimitOptions
	if cfg.RateLimit.Enabled {
		if cfg.RateLimit.Backend == "database" {
			dbLimiter := services.NewDBRateLimiter(db.DB)
			dbLimiter.StartCleanupWorker(context.Background(), 5*time.Minute, time.Hour)
			rateLimiter = dbLimiter
			slog.Info("rate limiting enabled", "backend", "database", "limit", cfg.RateLimit.IPLimit, "window_secs", cfg.RateLimit.IPWindowSecs)
		} else {
			memLimiter := services.NewInMemoryRateLimiter()
			memLimiter.StartCleanupWorker(context.Background(), 5*time.Minute, time.Hour)
			rateLimiter = memLimiter
			slog.Info("rate limiting enabled", "backend", "in-memory", "limit", cfg.RateLimit.IPLimit, "window_secs", cfg.RateLimit.IPWindowSecs)
		}
		rateLimitConfig = &handlers.RateLimitOptions{
			Enabled:    true,
			Limit:      cfg.RateLimit.IPLimit,
			WindowSecs: cfg.RateLimit.IPWindowSecs,
		}
	} else {
		rateLimiter = services.NewNoOpRateLimiter()
		slog.Warn("rate limiting is disabled")
	}

	// Initialize email service
	emailService, err := services.NewEmailService(&cfg.Email)
	if err != nil {
		log.Fatalf("Failed to initialize email service: %v", err)
	}
	if cfg.Email.Enabled {
		slog.Info("email verification enabled", "backend", emailService.Backend())
	} else {
		slog.Warn("email verification disabled", "backend", emailService.Backend())
	}

	// Initialize notification queue and service
	notificationQueue := database.NewDatabaseQueue(db)
	notificationService := services.NewNotificationService(notificationQueue)

	// Start notification cleanup worker (runs every 24 hours)
	notificationQueue.StartCleanupWorker(context.Background(), 24*time.Hour, time.Duration(cfg.Notification.RetentionDays)*24*time.Hour)

	// Initialize email templates
	appName := "Community Rapid Response"
	loginURL := cfg.Email.VerificationURL // Reuse email verification URL base
	if loginURL == "" {
		loginURL = "http://localhost:3000/login"
	}
	emailTemplates := services.NewEmailTemplates(appName, loginURL)

	// Start notification worker
	notificationWorker := services.NewNotificationWorker(
		notificationQueue,
		emailService,
		emailTemplates,
		userRepo,
		regionRepo,
		encryptedSecretRepo,
		&cfg.Notification,
	)
	groupRepo := database.NewGroupRepository(db)
	notificationWorker.SetGroupNoticeMemberLookup(groupRepo)
	notificationWorker.Start(context.Background())

	// Governance worker: later governance tasks register their jobs here.
	groupHistoryRepo := database.NewGroupHistoryRepository(db)
	groupOperatorRequestRepo := database.NewGroupOperatorRequestRepository(db)
	governanceWorker := services.NewGovernanceWorker(time.Hour)
	governanceWorker.Register(services.GovernanceJob{
		Name: "retry_governance_notices",
		Run: func(ctx context.Context) error {
			n, err := notificationQueue.RequeueFailedGovernanceNotices(ctx, database.GovernanceNoticeMaxAttempts, database.GovernanceNoticeRetryDelay)
			if n > 0 {
				slog.Info("requeued failed governance notices", "count", n)
			}
			return err
		},
	})
	governanceWorker.Register(services.GovernanceJob{
		Name: "purge_group_history",
		Run: func(ctx context.Context) error {
			n, err := groupHistoryRepo.PurgeDeletedGroupsOlderThan(ctx, groupHistoryRetention)
			if n > 0 {
				slog.Info("purged deleted groups' history", "count", n)
			}
			return err
		},
	})
	governanceWorker.Register(services.GovernanceJob{
		Name: "purge_operator_requests",
		Run: func(ctx context.Context) error {
			n, err := groupOperatorRequestRepo.PurgeClosedOlderThan(ctx, operatorRequestRetention)
			if n > 0 {
				slog.Info("purged closed operator requests", "count", n)
			}
			return err
		},
	})
	proposalRepo := database.NewProposalRepository(db, userRepo, groupHistoryRepo, auditRepo)
	governanceWorker.Register(services.GovernanceJob{
		Name: "expire_proposals",
		Run: func(ctx context.Context) error {
			n, err := proposalRepo.ExpireProposals(ctx)
			if n > 0 {
				slog.Info("expired group proposals", "count", n)
			}
			return err
		},
	})
	governanceWorker.Register(services.GovernanceJob{
		Name: "purge_closed_proposals",
		Run: func(ctx context.Context) error {
			n, err := proposalRepo.PurgeClosedOlderThan(ctx, proposalRetention)
			if n > 0 {
				slog.Info("purged closed group proposals", "count", n)
			}
			return err
		},
	})
	governanceWorker.Start(context.Background())

	// Initialize password reset repository
	passwordResetRepo := database.NewPasswordResetRepository(db)
	passwordResetRepo.StartCleanupWorker(context.Background(), 24*time.Hour)

	// Initialize middleware
	jwtAuth := middleware.NewJWTAuth(&cfg.JWT)

	// Set up user status cache for token revocation (60s TTL)
	statusCache := middleware.NewUserStatusCache(userRepo, 60*time.Second)
	jwtAuth.SetStatusCache(statusCache)

	// Derive base URL from login URL for password reset links
	baseURL := loginURL
	// Strip trailing path components like /login to get the base URL
	if idx := len(baseURL) - 1; idx > 0 {
		for idx > 0 && baseURL[idx] != '/' {
			idx--
		}
		if idx > 0 {
			baseURL = baseURL[:idx]
		}
	}

	// Initialize handlers
	authHandler := handlers.NewAuthHandlerWithEmailService(
		db,
		userRepo,
		jwtAuth,
		emailService,
		cfg.JWT.Secret,
		cfg.Server.SecureCookies,
		cfg.MFA.Required,
		auditRepo,
		passwordResetRepo,
		emailTemplates,
		baseURL,
		encryptionKeyRepo,
	)
	authHandler.SetRateLimiter(rateLimiter)
	authHandler.SetBlockedEmailKeySource(cfg.MFA.EncryptionKey, cfg.JWT.Secret)

	mfaHandler := handlers.NewMFAHandler(db, userRepo, mfaService, jwtAuth, cfg.Server.SecureCookies, auditRepo)
	regionHandler := handlers.NewRegionHandler(regionRepo, userRepo, mapboxService, auditRepo)
	verificationHandler := handlers.NewVerificationHandler(
		db,
		verificationRepo,
		userRepo,
		regionRepo,
		mailService,
		mapboxService,
		auditRepo,
	)
	adminHandler := handlers.NewAdminHandler(userRepo, regionRepo, auditRepo)
	adminHandler.SetBlockedEmailKeySource(cfg.MFA.EncryptionKey, cfg.JWT.Secret)

	// Initialize NCES service for lazy-loading district boundaries
	ncesService := services.NewNCESService()

	// Initialize meshtastic channel repository
	meshtasticChannelRepo := database.NewMeshtasticChannelRepository(db)

	// Initialize group repository and handler
	groupHandler := handlers.NewGroupHandler(db, groupRepo, signalGroupRepo, meshtasticChannelRepo, regionRepo, userRepo, auditRepo, encryptedSecretRepo)
	groupHandler.SetRateLimiter(rateLimiter)
	groupHandler.SetGroupHistoryRepository(database.NewGroupHistoryRepository(db))

	// Initialize school handler
	schoolHandler := handlers.NewSchoolHandler(
		schoolRepo, districtRepo, groupRepo, userRepo, auditRepo, ncesService,
	)

	// Initialize connection repository and handler
	connectionRepo := database.NewConnectionRepository(db)
	connectionHandler := handlers.NewConnectionHandler(connectionRepo, groupRepo, auditRepo, encryptedSecretRepo, userRepo)

	// Initialize encryption handler
	encryptionHandler := handlers.NewEncryptionHandler(db, encryptionKeyRepo, encryptedSecretRepo, regionRepo, schoolRepo, userRepo, groupRepo, signalGroupRepo, connectionRepo, auditRepo)

	// Wire status cache to handlers for immediate cache eviction on privilege changes
	adminHandler.SetStatusCache(statusCache)
	verificationHandler.SetStatusCache(statusCache)
	if cfg.RateLimit.Enabled {
		verificationHandler.SetWrongCodeLimiter(services.NewWrongCodeLimiter(10, 24*time.Hour, time.Now))
	}

	// Wire JWT auth to verification handler for issuing fresh tokens after postcard verification
	verificationHandler.SetJWTAuth(jwtAuth, cfg.Server.SecureCookies)

	// Wire notification service to handlers
	verificationHandler.SetNotificationService(notificationService)
	encryptionHandler.SetNotificationService(notificationService)

	passwordChecker := handlers.NewPasswordChecker(db, userRepo)
	authHandler.SetPasswordChecker(passwordChecker)
	encryptionHandler.SetPasswordChecker(passwordChecker)
	if !authHandler.HasPasswordChecker() || !encryptionHandler.HasPasswordChecker() {
		log.Fatalf("Password checker is not set on every handler that confirms passwords")
	}

	// Setup CSRF protection
	csrfConfig := &handlers.CSRFConfig{
		Enabled:       true,
		Secret:        cfg.JWT.Secret,
		SecureCookies: cfg.Server.SecureCookies,
	}

	securityConfig := &middleware.SecurityConfig{
		SecureCookies: cfg.Server.SecureCookies,
		CSPDirectives: CSPDirectives,
	}

	// Setup router
	router := handlers.NewRouter(
		authHandler,
		mfaHandler,
		regionHandler,
		verificationHandler,
		adminHandler,
		schoolHandler,
		encryptionHandler,
		groupHandler,
		connectionHandler,
		jwtAuth,
		rateLimiter,
		rateLimitConfig,
		csrfConfig,
		cfg.CORS.AllowedOrigins,
		securityConfig,
	)

	// Create HTTP server
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	server := &http.Server{
		Addr:              addr,
		Handler:           router.Setup(),
		ReadTimeout:       cfg.Server.ReadTimeout,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       120 * time.Second,
	}

	// Start server in goroutine
	go func() {
		slog.Info("server starting", "addr", addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down server")

	// Graceful shutdown with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}

	slog.Info("server stopped")
}
