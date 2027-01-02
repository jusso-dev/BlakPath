// Command worker runs the BlakPath Asynq background worker and periodic
// maintenance scheduler with graceful SIGTERM/SIGINT draining.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/outlook"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/observability"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
	"github.com/jusso-dev/BlakPath/backend/internal/worker"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "verify worker heartbeat freshness and exit")
	flag.Parse()

	if *healthcheck {
		if err := worker.CheckHeartbeat(
			worker.HeartbeatPathFromEnv(),
			worker.HeartbeatMaxAgeFromEnv(),
			time.Now(),
		); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "worker healthcheck failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", slog.String("err", err.Error()))
		os.Exit(1)
	}

	logger := newLogger(cfg.LogLevel).With(slog.String("component", "worker"))
	slog.SetDefault(logger)

	tracer := observability.NewTracerFromEnv("blakpath-worker", logger)
	observability.SetDefaultTracer(tracer)

	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()

	pool, err := db.NewPool(ctx, cfg, db.RoleWorker)
	if err != nil {
		logger.Error("failed to connect to postgres", slog.String("err", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	tcService := tenantcrypto.NewService(pool, cfg, nil)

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
	}, tcService)
	if err != nil {
		logger.Error("failed to initialise S3 client", slog.String("err", err.Error()))
		os.Exit(1)
	}

	suppressionFn := func(c context.Context, addr string) (bool, error) {
		var exists bool
		err := pool.QueryRow(c,
			`SELECT EXISTS (
				SELECT 1 FROM email_suppressions
				WHERE address_hash = $1 AND cleared_at IS NULL
			)`,
			crypto.SHA256Hex(strings.ToLower(strings.TrimSpace(addr))),
		).Scan(&exists)
		return exists, err
	}

	mailer, err := email.NewSender(ctx, email.Config{
		Transport:           cfg.EmailTransport,
		NodeEnv:             cfg.NodeEnv,
		SMTPHost:            cfg.SMTPHost,
		SMTPPort:            cfg.SMTPPort,
		From:                cfg.SMTPFrom,
		Region:              cfg.AppRegion,
		SESConfigurationSet: cfg.SESConfigurationSet,
	}, suppressionFn, logger)
	if err != nil {
		logger.Error("failed to initialise email sender", slog.String("err", err.Error()))
		os.Exit(1)
	}

	enqueuer, err := worker.NewEnqueuer(cfg.RedisURL)
	if err != nil {
		logger.Error("failed to initialise asynq enqueuer", slog.String("err", err.Error()))
		os.Exit(1)
	}
	defer func() { _ = enqueuer.Close() }()

	redisOpt, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		logger.Error("invalid REDIS_URL", slog.String("err", err.Error()))
		os.Exit(1)
	}
	redisClient := redis.NewClient(redisOpt)
	defer func() { _ = redisClient.Close() }()

	outlookSvc := outlook.NewService(outlook.ServiceOptions{
		Pool:   pool,
		Config: cfg,
		Crypto: tcService,
		EnqueueConnSync: func(ctx context.Context, orgID, connID, syncMode, corrID string) error {
			return enqueuer.EnqueueOutlookSyncConnection(ctx, orgID, connID, syncMode, corrID)
		},
		Logger: logger,
	})

	metricsReg := observability.NewRegistry()

	srv, err := worker.NewServer(cfg.RedisURL, worker.Deps{
		Pool:           pool,
		Config:         cfg,
		S3:             s3Client,
		Crypto:         tcService,
		Email:          mailer,
		Enqueuer:       enqueuer,
		OutlookService: outlookSvc,
		Logger:         logger,
		Metrics:        metricsReg,
		Tracer:         tracer,
	})
	if err != nil {
		logger.Error("failed to initialise worker server", slog.String("err", err.Error()))
		os.Exit(1)
	}

	sched, err := worker.NewScheduler(cfg.RedisURL, pool, worker.DefaultSchedulerIntervals(), logger)
	if err != nil {
		logger.Error("failed to initialise worker scheduler", slog.String("err", err.Error()))
		os.Exit(1)
	}

	if err := sched.Start(ctx); err != nil {
		logger.Error("failed to start tenant schedule sync", slog.String("err", err.Error()))
		os.Exit(1)
	}
	if err := srv.Start(); err != nil {
		logger.Error("failed to start worker server", slog.String("err", err.Error()))
		sched.Shutdown()
		os.Exit(1)
	}

	heartbeatDone := worker.StartHeartbeatLoop(
		ctx,
		worker.HeartbeatPathFromEnv(),
		worker.DefaultHeartbeatInterval,
		func(c context.Context) error {
			return redisClient.Ping(c).Err()
		},
		logger,
	)

	logger.Info("blakpath worker started",
		slog.Any("queues", worker.AllQueues),
		slog.Int("concurrency", cfg.DatabaseWorkerPoolMax),
	)

	<-ctx.Done()
	logger.Info("shutdown requested — draining worker queues",
		slog.Duration("grace", worker.DefaultShutdownGrace),
	)

	done := make(chan struct{})
	go func() {
		sched.Shutdown()
		srv.Shutdown()
		<-heartbeatDone
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := tracer.Shutdown(flushCtx); err != nil {
			logger.Warn("otel tracer shutdown error", slog.String("err", err.Error()))
		}
		cancel()
		close(done)
	}()

	select {
	case <-done:
		logger.Info("worker shutdown complete")
	case <-time.After(worker.DefaultShutdownGrace):
		logger.Error("worker shutdown deadline exceeded — forcing exit",
			slog.Duration("grace", worker.DefaultShutdownGrace),
		)
		os.Exit(1)
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}
