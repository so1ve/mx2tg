package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadWithEnvOverridesAndValidation(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	raw := `
[matrix]
homeserver = "https://matrix.so1ve.dev/"
user_id = "@i:so1ve.dev"

[telegram]
supergroup_id = -100123456
allowed_user_id = 42
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	// Missing bot token fails validation.
	t.Setenv("MX2TG_TELEGRAM_BOT_TOKEN", "")
	if _, err := Load(cfgPath); err == nil || !strings.Contains(err.Error(), "telegram.bot_token") {
		t.Fatalf("expected bot_token validation error, got %v", err)
	}

	// Env overrides satisfy required secrets and trim trailing slash.
	t.Setenv("MX2TG_TELEGRAM_BOT_TOKEN", "bot_secret")
	t.Setenv("MX2TG_MATRIX_ACCESS_TOKEN", "tok_secret")
	t.Setenv("MX2TG_MATRIX_DEVICE_ID", "DEV1")
	t.Setenv("MX2TG_MATRIX_RECOVERY_KEY", "rec_secret")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Matrix.Homeserver != "https://matrix.so1ve.dev" {
		t.Fatalf("expected trimmed homeserver, got %q", cfg.Matrix.Homeserver)
	}
	if cfg.Telegram.BotToken != "bot_secret" || cfg.Matrix.AccessToken != "tok_secret" || cfg.Matrix.DeviceID != "DEV1" || cfg.Matrix.RecoveryKey != "rec_secret" {
		t.Fatalf("env overrides not applied: %+v", cfg)
	}
	if !*cfg.Bridge.AutoBridgeDMs || !*cfg.Matrix.EncryptNewDMs {
		t.Fatalf("expected bool defaults to be true")
	}
}
