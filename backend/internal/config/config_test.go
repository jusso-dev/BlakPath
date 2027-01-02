package config

import (
	"strings"
	"testing"
)

func baseEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":       "postgres://blakpath:blakpath@localhost:5432/blakpath_test",
		"REDIS_URL":          "redis://localhost:6379",
		"BETTER_AUTH_SECRET": strings.Repeat("a", 32),
	}
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadFromDefaults(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(baseEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 3000 {
		t.Errorf("Port = %d, want 3000", cfg.Port)
	}
	if !cfg.IsDevelopment() || cfg.IsProduction() {
		t.Errorf("NodeEnv = %q, want development", cfg.NodeEnv)
	}
	if cfg.AppURL != "http://localhost:3000" {
		t.Errorf("AppURL = %q", cfg.AppURL)
	}
	if cfg.AppRegion != "ap-southeast-2" {
		t.Errorf("AppRegion = %q", cfg.AppRegion)
	}
	if cfg.S3Region != "ap-southeast-2" || !cfg.S3ForcePathStyle {
		t.Errorf("unexpected S3 defaults: region=%q pathStyle=%v", cfg.S3Region, cfg.S3ForcePathStyle)
	}
	if cfg.S3BucketQuarantine != "blakpath-quarantine" ||
		cfg.S3BucketEvidence != "blakpath-evidence" ||
		cfg.S3BucketAuditAnchors != "blakpath-audit-anchors" {
		t.Errorf("unexpected S3 bucket defaults")
	}
	if cfg.ClamAVHost != "localhost" || cfg.ClamAVPort != 3310 {
		t.Errorf("unexpected ClamAV defaults")
	}
	if cfg.SMTPHost != "localhost" || cfg.SMTPPort != 1025 || cfg.EmailTransport != "smtp" {
		t.Errorf("unexpected email defaults")
	}
	if cfg.AIFeaturesEnabled {
		t.Errorf("AIFeaturesEnabled should default to false")
	}
	if cfg.FrontendDistDir != "../frontend/dist" {
		t.Errorf("FrontendDistDir = %q", cfg.FrontendDistDir)
	}
	origin, err := cfg.AppOrigin()
	if err != nil || origin != "http://localhost:3000" {
		t.Errorf("AppOrigin = %q, %v", origin, err)
	}
}

func TestLoadFromRejectsInvalidAndProductionUnsafeVars(t *testing.T) {
	t.Run("missing required secrets and URLs", func(t *testing.T) {
		_, err := LoadFrom(mapLookup(map[string]string{}))
		if err == nil {
			t.Fatal("expected error for missing required config")
		}
		for _, key := range []string{"DATABASE_URL", "REDIS_URL", "BETTER_AUTH_SECRET"} {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("error %q missing key %q", err.Error(), key)
			}
		}
	})

	t.Run("short BETTER_AUTH_SECRET does not leak value", func(t *testing.T) {
		env := baseEnv()
		env["BETTER_AUTH_SECRET"] = "super-secret-too-short"
		_, err := LoadFrom(mapLookup(env))
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), "super-secret-too-short") {
			t.Fatal("error leaked secret value")
		}
	})

	t.Run("S3 access key pair must be set together", func(t *testing.T) {
		env := baseEnv()
		env["S3_ACCESS_KEY_ID"] = "minio"
		_, err := LoadFrom(mapLookup(env))
		if err == nil || !strings.Contains(err.Error(), "S3_ACCESS_KEY_ID") {
			t.Fatalf("expected S3 pair error, got %v", err)
		}
	})

	t.Run("production refuses local keys and bootstrap token", func(t *testing.T) {
		env := baseEnv()
		env["NODE_ENV"] = "production"
		env["ENCRYPTION_LOCAL_KEY"] = strings.Repeat("A", 44)
		env["KMS_ENDPOINT"] = "http://localhost:4566"
		env["PILOT_BOOTSTRAP_TOKEN"] = strings.Repeat("b", 32)
		env["COA_SIGNING_LOCAL_KEY_PEM"] = "-----BEGIN PRIVATE KEY-----"
		_, err := LoadFrom(mapLookup(env))
		if err == nil {
			t.Fatal("expected production validation error")
		}
		for _, key := range []string{
			"ENCRYPTION_LOCAL_KEY",
			"KMS_ENDPOINT",
			"PILOT_BOOTSTRAP_TOKEN",
			"COA_SIGNING_LOCAL_KEY_PEM",
		} {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("expected error to mention %s, got %v", key, err)
			}
		}
	})
}

func TestLoadFromOverrides(t *testing.T) {
	env := baseEnv()
	env["PORT"] = "8080"
	env["NODE_ENV"] = "test"
	env["APP_URL"] = "https://app.blakpath.org.au/some/path"
	env["S3_FORCE_PATH_STYLE"] = "0"
	env["AI_FEATURES_ENABLED"] = "true"
	env["EMAIL_TRANSPORT"] = "ses"
	env["FRONTEND_DIST_DIR"] = "/srv/frontend"

	cfg, err := LoadFrom(mapLookup(env))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 8080 || !cfg.IsTest() || cfg.S3ForcePathStyle || !cfg.AIFeaturesEnabled {
		t.Fatalf("unexpected overrides: %+v", cfg)
	}
	origin, err := cfg.AppOrigin()
	if err != nil || origin != "https://app.blakpath.org.au" {
		t.Fatalf("AppOrigin = %q, %v", origin, err)
	}
}
