package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWriteAndCheckHeartbeat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.heartbeat")
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	// Missing file fails.
	if err := CheckHeartbeat(path, 45*time.Second, now); err == nil {
		t.Fatal("expected missing heartbeat to fail")
	}

	// Fresh heartbeat passes.
	if err := WriteHeartbeat(path, now); err != nil {
		t.Fatalf("WriteHeartbeat failed: %v", err)
	}
	if err := CheckHeartbeat(path, 45*time.Second, now.Add(10*time.Second)); err != nil {
		t.Fatalf("expected fresh heartbeat to pass, got %v", err)
	}

	// Stale heartbeat fails.
	if err := CheckHeartbeat(path, 45*time.Second, now.Add(46*time.Second)); err == nil {
		t.Fatal("expected stale heartbeat to fail")
	}

	// Corrupt file fails.
	if err := os.WriteFile(path, []byte("not-a-timestamp\n"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if err := CheckHeartbeat(path, 45*time.Second, now); err == nil {
		t.Fatal("expected corrupt heartbeat to fail")
	}
}

func TestStartHeartbeatLoopStopsUpdatingOnDependencyFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.heartbeat")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var healthy atomic.Bool
	healthy.Store(true)

	ctx, cancel := context.WithCancel(context.Background())
	done := StartHeartbeatLoop(ctx, path, 20*time.Millisecond, func(context.Context) error {
		if !healthy.Load() {
			return errors.New("redis connection refused")
		}
		return nil
	}, logger)

	// Initial beat must exist immediately and pass check.
	if err := CheckHeartbeat(path, 5*time.Second, time.Now()); err != nil {
		cancel()
		<-done
		t.Fatalf("expected initial heartbeat to pass, got %v", err)
	}

	// Simulate Redis loss: heartbeat must stop advancing and eventually fail a tight maxAge check.
	healthy.Store(false)
	time.Sleep(60 * time.Millisecond)
	if err := CheckHeartbeat(path, 30*time.Millisecond, time.Now()); err == nil {
		cancel()
		<-done
		t.Fatal("expected heartbeat to go stale after Redis failure")
	}

	// Cancel context: heartbeat file is removed cleanly.
	cancel()
	<-done
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected heartbeat file to be removed on shutdown, stat err=%v", err)
	}
}
