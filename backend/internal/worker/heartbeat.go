package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultHeartbeatPath is the writable scratch path updated while the worker
	// can reach Redis. Read-only root filesystems mount /tmp as emptyDir.
	DefaultHeartbeatPath = "/tmp/blakpath-worker.heartbeat"

	// DefaultHeartbeatInterval is how often the worker verifies Redis connectivity
	// and refreshes the heartbeat timestamp.
	DefaultHeartbeatInterval = 10 * time.Second

	// DefaultHeartbeatMaxAge is the maximum allowed age of the heartbeat file
	// before the liveness probe treats the worker as unhealthy and restarts it.
	DefaultHeartbeatMaxAge = 45 * time.Second

	heartbeatPingTimeout = 3 * time.Second
)

// HeartbeatPathFromEnv returns the configured heartbeat file path or the default.
func HeartbeatPathFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("WORKER_HEARTBEAT_FILE")); v != "" {
		return v
	}
	return DefaultHeartbeatPath
}

// HeartbeatMaxAgeFromEnv returns the maximum allowed heartbeat age.
func HeartbeatMaxAgeFromEnv() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("WORKER_HEARTBEAT_MAX_AGE_SECONDS")); raw != "" {
		if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
	}
	return DefaultHeartbeatMaxAge
}

// WriteHeartbeat atomically writes now (UTC RFC3339Nano) to path.
func WriteHeartbeat(path string, now time.Time) error {
	if path == "" {
		return errors.New("heartbeat path is required")
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".blakpath-hb-*")
	if err != nil {
		return fmt.Errorf("create temp heartbeat: %w", err)
	}
	tmpName := tmp.Name()
	payload := now.UTC().Format(time.RFC3339Nano) + "\n"
	if _, err := tmp.WriteString(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp heartbeat: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp heartbeat: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename heartbeat: %w", err)
	}
	return nil
}

// CheckHeartbeat validates that path exists and holds a timestamp within maxAge of now.
func CheckHeartbeat(path string, maxAge time.Duration, now time.Time) error {
	if path == "" {
		return errors.New("heartbeat path is required")
	}
	if maxAge <= 0 {
		maxAge = DefaultHeartbeatMaxAge
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read heartbeat: %w", err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return errors.New("heartbeat file is empty")
	}
	ts, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return fmt.Errorf("parse heartbeat timestamp: %w", err)
	}
	age := now.UTC().Sub(ts)
	if age > maxAge {
		return fmt.Errorf("heartbeat stale (%s old, max %s)", age.Round(time.Millisecond), maxAge)
	}
	if age < -5*time.Minute {
		return fmt.Errorf("heartbeat timestamp is far in the future (%s)", (-age).Round(time.Millisecond))
	}
	return nil
}

// StartHeartbeatLoop runs an immediate dependency check and then refreshes path
// on interval whenever checkFn returns nil. If checkFn fails (for example, when
// Redis becomes unreachable), the heartbeat stops advancing so container
// liveness probes fail and restart the worker pod. On context cancellation, the
// heartbeat file is removed.
func StartHeartbeatLoop(
	ctx context.Context,
	path string,
	interval time.Duration,
	checkFn func(context.Context) error,
	logger *slog.Logger,
) <-chan struct{} {
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	if logger == nil {
		logger = slog.Default()
	}

	beat := func() {
		cctx, cancel := context.WithTimeout(ctx, heartbeatPingTimeout)
		defer cancel()
		if err := checkFn(cctx); err != nil {
			logger.Warn("worker heartbeat check failed; liveness will expire if connectivity does not recover",
				slog.String("signal", "worker_heartbeat_failed"),
				slog.Bool("alert", true),
				slog.String("err", err.Error()),
			)
			return
		}
		if err := WriteHeartbeat(path, time.Now()); err != nil {
			logger.Warn("failed to write worker heartbeat file",
				slog.String("path", path),
				slog.String("err", err.Error()),
			)
		}
	}

	beat()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = os.Remove(path)
				return
			case <-ticker.C:
				beat()
			}
		}
	}()
	return done
}
