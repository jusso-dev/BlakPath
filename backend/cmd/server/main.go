package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/jusso-dev/BlakPath/backend/internal/auth"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/correspondence"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/forms"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/integrations"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/outlook"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/pagedata"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/tenancy"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/observability"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
	"github.com/jusso-dev/BlakPath/backend/internal/worker"
)

// queueAdapter bridges *worker.Enqueuer to applications.QueueEnqueuer.
type queueAdapter struct {
	enq *worker.Enqueuer
}

func (a *queueAdapter) EnqueueMalwareScan(ctx context.Context, orgID, evidenceID, correlationID string) error {
	if a == nil || a.enq == nil {
		return nil
	}
	return a.enq.EnqueueMalwareScan(ctx, orgID, evidenceID, correlationID)
}

func (a *queueAdapter) EnqueueEmailDelivery(ctx context.Context, orgID, messageID, correlationID string) error {
	if a == nil || a.enq == nil {
		return nil
	}
	return a.enq.EnqueueLetterEmail(ctx, orgID, messageID, correlationID)
}

func (a *queueAdapter) EnqueueApplicationImport(ctx context.Context, orgID, importJobID, correlationID string) error {
	if a == nil || a.enq == nil {
		return nil
	}
	return a.enq.EnqueueApplicationImport(ctx, orgID, importJobID, correlationID)
}

func buildSuppressionCheck(pool *pgxpool.Pool) email.SuppressionFunc {
	return func(ctx context.Context, address string) (bool, error) {
		norm := strings.ToLower(strings.TrimSpace(address))
		if norm == "" {
			return false, nil
		}
		hash := crypto.SHA256Hex(norm)
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM email_suppressions
				WHERE address_hash = $1 AND cleared_at IS NULL
			)
		`, hash).Scan(&exists)
		return exists, err
	}
}

func buildRouter(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, rdb *redis.Client, enq *worker.Enqueuer, logger *slog.Logger) (http.Handler, error) {
	tcSvc := tenantcrypto.NewService(pool, cfg, nil)

	s3Client, err := storage.NewS3Client(ctx, storage.S3Config{
		Region:           cfg.S3Region,
		Endpoint:         cfg.S3Endpoint,
		ForcePathStyle:   cfg.S3ForcePathStyle,
		AccessKeyID:      cfg.S3AccessKeyID,
		SecretAccessKey:  cfg.S3SecretAccessKey,
		QuarantineBucket: cfg.S3BucketQuarantine,
		EvidenceBucket:   cfg.S3BucketEvidence,
		KMSKeyID:         cfg.S3KMSKeyID,
		Production:       cfg.IsProduction(),
	}, tcSvc)
	if err != nil {
		return nil, fmt.Errorf("init s3 client: %w", err)
	}

	mailer, err := email.NewSender(ctx, email.Config{
		Transport:           cfg.EmailTransport,
		NodeEnv:             cfg.NodeEnv,
		SMTPHost:            cfg.SMTPHost,
		SMTPPort:            cfg.SMTPPort,
		From:                cfg.SMTPFrom,
		Region:              cfg.AppRegion,
		SESConfigurationSet: cfg.SESConfigurationSet,
	}, buildSuppressionCheck(pool), logger)
	if err != nil {
		logger.Warn("email sender unavailable; continuing with nil mailer", "err", err)
		mailer = nil
	}

	var counterStore middleware.CounterStore
	if rdb != nil {
		counterStore = middleware.NewRedisCounterStore(rdb)
	} else {
		counterStore = middleware.NewMemoryCounterStore(time.Now)
	}
	limiter := middleware.NewRateLimiter(counterStore, cfg)
	signInGuard := middleware.NewSignInGuard(counterStore, cfg.BetterAuthSecret)
	authenticator := middleware.NewAuthenticator(pool, cfg)

	authHandler, err := auth.NewHandler(auth.Dependencies{
		Pool:          pool,
		Config:        cfg,
		Authenticator: authenticator,
		RateLimiter:   limiter,
		SignInGuard:   signInGuard,
		Mailer:        mailer,
		Logger:        logger,
	})
	if err != nil {
		return nil, fmt.Errorf("init auth handler: %w", err)
	}

	tenancyHandler, err := tenancy.NewHandler(tenancy.Dependencies{
		Pool:          pool,
		Config:        cfg,
		Authenticator: authenticator,
		RateLimiter:   limiter,
		TenantCrypto:  tcSvc,
		Mailer:        mailer,
		Logger:        logger,
	})
	if err != nil {
		return nil, fmt.Errorf("init tenancy handler: %w", err)
	}

	appsHandler := applications.NewHandler(pool, cfg, authenticator, tcSvc, s3Client, &queueAdapter{enq: enq})

	meetingsHandler := meetings.NewHandler(pool, authenticator, tcSvc, mailer)
	if enq != nil {
		meetingsHandler.EnqueueEmail = func(ctx context.Context, orgID, correlationID, messageID string) error {
			return enq.EnqueueLetterEmail(ctx, orgID, messageID, correlationID)
		}
		meetingsHandler.EnqueueOutlookEventSync = func(ctx context.Context, orgID, entityType, entityID string, deleted bool) error {
			return enq.EnqueueOutlookSyncPush(ctx, orgID, entityType, entityID, deleted, middleware.GetCorrelationID(ctx))
		}
	}

	var enqueueOutlookConn outlook.EnqueueConnectionSyncFunc
	if enq != nil {
		enqueueOutlookConn = func(ctx context.Context, orgID, connID, syncMode, corrID string) error {
			return enq.EnqueueOutlookSyncConnection(ctx, orgID, connID, syncMode, corrID)
		}
	}
	outlookSvc := outlook.NewService(outlook.ServiceOptions{
		Pool:            pool,
		Config:          cfg,
		Crypto:          tcSvc,
		EnqueueConnSync: enqueueOutlookConn,
		Logger:          logger,
	})
	outlookHandler := outlook.NewHandler(outlookSvc, authenticator)

	certsHandler := certificates.NewHandler(pool, cfg, authenticator, tcSvc, s3Client, limiter)

	corrHandler := correspondence.NewHandler(pool, cfg, authenticator, tcSvc, s3Client, limiter)
	if enq != nil {
		corrHandler.EnqueueLetter = func(ctx context.Context, orgID, correlationID, messageID string) error {
			return enq.EnqueueLetterEmail(ctx, orgID, messageID, correlationID)
		}
	}

	formsSvc := forms.NewService(forms.ServiceOptions{
		Pool:   pool,
		Config: cfg,
		Crypto: tcSvc,
		Store:  s3Client,
		EnqueueInvitationEmail: func(ctx context.Context, orgID, invitationID, correlationID string) error {
			if enq == nil {
				return nil
			}
			return enq.EnqueueInvitationEmail(ctx, orgID, "form", invitationID, correlationID)
		},
		EnqueueEvidenceScan: func(ctx context.Context, orgID, evidenceID, correlationID string) error {
			if enq == nil {
				return nil
			}
			return enq.EnqueueMalwareScan(ctx, orgID, evidenceID, correlationID)
		},
	})
	formsHandler := forms.NewHandler(formsSvc, cfg, authenticator, limiter)

	govHandler := governance.NewHandler(governance.Options{
		Pool:   pool,
		Config: cfg,
		Auth:   authenticator,
		Crypto: tcSvc,
		Store:  s3Client,
		EnqueueExport: func(ctx context.Context, orgID, exportRequestID, correlationID string) error {
			if enq == nil {
				return nil
			}
			return enq.EnqueueExportGenerate(ctx, orgID, exportRequestID, correlationID)
		},
		EnqueueNotification: func(ctx context.Context, orgID, notificationID, correlationID string) error {
			if enq == nil {
				return nil
			}
			return enq.EnqueueNotificationEmail(ctx, orgID, notificationID, correlationID)
		},
	})

	snsVerifier := &email.SNSVerifier{
		WebhookSecret:    cfg.EmailWebhookSecret,
		ExpectedTopicARN: cfg.EmailSNSTopicARN,
	}
	integrationsHandler := integrations.NewHandler(integrations.Deps{
		Pool:        pool,
		Config:      cfg,
		Auth:        authenticator,
		Limiter:     limiter,
		Redis:       rdb,
		S3:          s3Client,
		Crypto:      tcSvc,
		Enqueuer:    enq,
		SNSVerifier: snsVerifier,
		Logger:      logger,
	})

	pageDataHandler := pagedata.NewHandler(pagedata.Deps{
		Pool:           pool,
		Config:         cfg,
		Auth:           authenticator,
		Crypto:         tcSvc,
		Limiter:        limiter,
		Applications:   appsHandler,
		Meetings:       meetingsHandler,
		Certificates:   certsHandler,
		Correspondence: corrHandler,
		Forms:          formsHandler,
		Governance:     govHandler,
	})

	spa, err := newSPAHandler(cfg.FrontendDistDir, authenticator, certsHandler)
	if err != nil {
		return nil, fmt.Errorf("init SPA handler (%s): %w", cfg.FrontendDistDir, err)
	}

	obsReg := observability.NewRegistry()

	r := chi.NewRouter()
	r.Use(chimw.Recoverer)
	r.Use(middleware.RequestID)
	r.Use(middleware.CorrelationID)
	r.Use(observability.HTTPMiddleware(obsReg, logger))
	r.Use(middleware.SecurityHeaders)
	r.Use(middleware.OriginVerify(cfg))
	r.Use(middleware.CSP(cfg))
	r.Use(middleware.MutationGuard(cfg))

	// Internal Prometheus metrics endpoint (refused at public edge).
	r.Get("/api/metrics", observability.MetricsHandler(obsReg))

	// Register all API handlers.
	authHandler.RegisterRoutes(r)
	tenancyHandler.RegisterRoutes(r)
	appsHandler.RegisterRoutes(r)
	meetingsHandler.RegisterRoutes(r)
	outlookHandler.RegisterRoutes(r)
	certsHandler.RegisterRoutes(r)
	corrHandler.RegisterRoutes(r)
	formsHandler.RegisterRoutes(r)
	govHandler.RegisterRoutes(r)
	integrationsHandler.RegisterRoutes(r)
	pageDataHandler.RegisterRoutes(r)

	// Serve Vite React SPA for all non-API routes.
	r.Get("/", spa.ServeHTTP)
	r.NotFound(spa.ServeHTTP)

	return r, nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "err", err)
		os.Exit(1)
	}

	tracer := observability.NewTracerFromEnv("blakpath-server", logger)
	observability.SetDefaultTracer(tracer)
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tracer.Shutdown(flushCtx); err != nil {
			logger.Warn("otel tracer shutdown error", "err", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		logger.Error("failed to connect to postgres", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	var rdb *redis.Client
	var enq *worker.Enqueuer
	if cfg.RedisURL != "" {
		opt, parseErr := redis.ParseURL(cfg.RedisURL)
		if parseErr != nil {
			logger.Error("invalid REDIS_URL", "err", parseErr)
			os.Exit(1)
		}
		rdb = redis.NewClient(opt)
		defer func() { _ = rdb.Close() }()

		enq, err = worker.NewEnqueuer(cfg.RedisURL)
		if err != nil {
			logger.Warn("asynq enqueuer unavailable", "err", err)
			enq = nil
		} else {
			defer func() { _ = enq.Close() }()
		}
	}

	handler, err := buildRouter(ctx, cfg, pool, rdb, enq, logger)
	if err != nil {
		logger.Error("failed to build HTTP router", "err", err)
		os.Exit(1)
	}

	addr := fmt.Sprintf(":%d", cfg.Port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("blakpath Go server listening", "addr", addr, "env", cfg.NodeEnv, "dist", cfg.FrontendDistDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("server shutdown error", "err", err)
			_ = tracer.Shutdown(shutdownCtx)
			os.Exit(1)
		}
		if err := tracer.Shutdown(shutdownCtx); err != nil {
			logger.Warn("otel tracer shutdown error", "err", err)
		}
	case err := <-errCh:
		logger.Error("server error", "err", err)
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = tracer.Shutdown(flushCtx)
		cancel()
		os.Exit(1)
	}
}
