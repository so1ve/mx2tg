package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const defaultMaxMediaBytes = 50 * 1024 * 1024

type Config struct {
	DataDir  string         `toml:"data_dir"`
	LogLevel string         `toml:"log_level"`
	Matrix   MatrixConfig   `toml:"matrix"`
	Telegram TelegramConfig `toml:"telegram"`
	Bridge   BridgeConfig   `toml:"bridge"`
}

type MatrixConfig struct {
	Homeserver          string `toml:"homeserver"`
	UserID              string `toml:"user_id"`
	AccessToken         string `toml:"access_token"`
	DeviceID            string `toml:"device_id"`
	DeviceName          string `toml:"device_name"`
	PickleKey           string `toml:"pickle_key"`
	RecoveryKey         string `toml:"recovery_key"`
	AutoAcceptDMInvites *bool  `toml:"auto_accept_dm_invites"`
	EncryptNewDMs       *bool  `toml:"encrypt_new_dms"`
}

type TelegramConfig struct {
	BotToken      string `toml:"bot_token"`
	SupergroupID  int64  `toml:"supergroup_id"`
	AllowedUserID int64  `toml:"allowed_user_id"`
	APIBaseURL    string `toml:"api_base_url"`
}

type BridgeConfig struct {
	AutoBridgeDMs    *bool `toml:"auto_bridge_dms"`
	SyncEdits        *bool `toml:"sync_edits"`
	SyncRedactions   *bool `toml:"sync_redactions"`
	SyncReactions    *bool `toml:"sync_reactions"`
	SyncTyping       *bool `toml:"sync_typing"`
	SyncReadReceipts *bool `toml:"sync_read_receipts"`
	MaxMediaBytes    int64 `toml:"max_media_bytes"`
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.applyEnvOverrides()
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyEnvOverrides() {
	if v := os.Getenv("MX2TG_DATA_DIR"); v != "" {
		c.DataDir = v
	}
	if v := os.Getenv("MX2TG_LOG_LEVEL"); v != "" {
		c.LogLevel = v
	}
	if v := os.Getenv("MX2TG_MATRIX_ACCESS_TOKEN"); v != "" {
		c.Matrix.AccessToken = v
	}
	if v := os.Getenv("MX2TG_MATRIX_DEVICE_ID"); v != "" {
		c.Matrix.DeviceID = v
	}
	if v := os.Getenv("MX2TG_MATRIX_PICKLE_KEY"); v != "" {
		c.Matrix.PickleKey = v
	}
	if v := os.Getenv("MX2TG_MATRIX_RECOVERY_KEY"); v != "" {
		c.Matrix.RecoveryKey = v
	}
	if v := os.Getenv("MX2TG_TELEGRAM_BOT_TOKEN"); v != "" {
		c.Telegram.BotToken = v
	}
}

func boolPtr(v bool) *bool { return &v }

func (c *Config) applyDefaults() {
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	if c.Matrix.DeviceName == "" {
		c.Matrix.DeviceName = "mx2tg"
	}
	if c.Matrix.AutoAcceptDMInvites == nil {
		c.Matrix.AutoAcceptDMInvites = boolPtr(true)
	}
	if c.Matrix.EncryptNewDMs == nil {
		c.Matrix.EncryptNewDMs = boolPtr(true)
	}
	if c.Telegram.APIBaseURL == "" {
		c.Telegram.APIBaseURL = "https://api.telegram.org"
	}
	c.Telegram.APIBaseURL = strings.TrimRight(c.Telegram.APIBaseURL, "/")
	c.Matrix.Homeserver = strings.TrimRight(c.Matrix.Homeserver, "/")

	if c.Bridge.AutoBridgeDMs == nil {
		c.Bridge.AutoBridgeDMs = boolPtr(true)
	}
	if c.Bridge.SyncEdits == nil {
		c.Bridge.SyncEdits = boolPtr(true)
	}
	if c.Bridge.SyncRedactions == nil {
		c.Bridge.SyncRedactions = boolPtr(true)
	}
	if c.Bridge.SyncReactions == nil {
		c.Bridge.SyncReactions = boolPtr(true)
	}
	if c.Bridge.SyncTyping == nil {
		c.Bridge.SyncTyping = boolPtr(true)
	}
	if c.Bridge.SyncReadReceipts == nil {
		c.Bridge.SyncReadReceipts = boolPtr(true)
	}
	if c.Bridge.MaxMediaBytes <= 0 {
		c.Bridge.MaxMediaBytes = defaultMaxMediaBytes
	}
}

func (c *Config) Validate() error {
	var errs []error
	if c.Matrix.Homeserver == "" {
		errs = append(errs, errors.New("matrix.homeserver is required"))
	}
	if c.Matrix.UserID == "" || !strings.HasPrefix(c.Matrix.UserID, "@") || !strings.Contains(c.Matrix.UserID, ":") {
		errs = append(errs, errors.New("matrix.user_id must be a full Matrix ID like @user:example.com"))
	}
	if c.Matrix.AccessToken != "" && c.Matrix.DeviceID == "" {
		errs = append(errs, errors.New("matrix.device_id is required when matrix.access_token is set"))
	}
	if c.Telegram.BotToken == "" {
		errs = append(errs, errors.New("telegram.bot_token is required"))
	}
	if c.Telegram.SupergroupID == 0 {
		errs = append(errs, errors.New("telegram.supergroup_id is required"))
	}
	if c.Telegram.AllowedUserID == 0 {
		errs = append(errs, errors.New("telegram.allowed_user_id is required"))
	}
	return errors.Join(errs...)
}
