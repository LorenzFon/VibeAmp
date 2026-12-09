// Package config reads the bridge's settings from the environment.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime setup of the bridge.
type Config struct {
	VibeBin       string
	Workspace     string
	VibeHome      string
	StateDir      string
	Model         string
	ReadOnly      bool
	MaxTurns      int
	TimeLimit     time.Duration
	MaxConcurrent int
	HTTPAddr      string
	Token         string
}

// FromEnv reads the bridge configuration from the environment, applying
// defaults that make the container work without extra settings.
func FromEnv() (Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return Config{}, fmt.Errorf("resolve working directory: %w", err)
	}
	home, _ := os.UserHomeDir()
	cfg := Config{
		VibeBin:       envOr("VIBE_BIN", "vibe"),
		Workspace:     envOr("VIBE_WORKSPACE", cwd),
		VibeHome:      envOr("VIBE_HOME", filepath.Join(home, ".vibe")),
		Model:         strings.TrimSpace(os.Getenv("VIBE_MODEL")),
		HTTPAddr:      strings.TrimSpace(os.Getenv("VIBE_MCP_HTTP")),
		Token:         strings.TrimSpace(os.Getenv("VIBE_MCP_TOKEN")),
		MaxTurns:      12,
		MaxConcurrent: 5,
		TimeLimit:     15 * time.Minute,
	}
	cfg.StateDir = envOr("VIBE_STATE_DIR", cfg.VibeHome)

	if raw := strings.TrimSpace(os.Getenv("VIBE_READ_ONLY")); raw != "" {
		readOnly, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("VIBE_READ_ONLY=%q: %w", raw, err)
		}
		cfg.ReadOnly = readOnly
	}
	if raw := strings.TrimSpace(os.Getenv("VIBE_MAX_TURNS")); raw != "" {
		turns, err := strconv.Atoi(raw)
		if err != nil || turns < 1 || turns > 60 {
			return Config{}, fmt.Errorf("VIBE_MAX_TURNS=%q: use a number between 1 and 60", raw)
		}
		cfg.MaxTurns = turns
	}
	if raw := strings.TrimSpace(os.Getenv("VIBE_MAX_CONCURRENT")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 16 {
			return Config{}, fmt.Errorf("VIBE_MAX_CONCURRENT=%q: use a number between 1 and 16", raw)
		}
		cfg.MaxConcurrent = n
	}
	if raw := strings.TrimSpace(os.Getenv("VIBE_TIME_LIMIT")); raw != "" {
		seconds, err := strconv.Atoi(raw)
		if err != nil || seconds < 30 || seconds > 3600 {
			return Config{}, fmt.Errorf("VIBE_TIME_LIMIT=%q: use seconds between 30 and 3600", raw)
		}
		cfg.TimeLimit = time.Duration(seconds) * time.Second
	}
	info, err := os.Stat(cfg.Workspace)
	if err != nil {
		return Config{}, fmt.Errorf("VIBE_WORKSPACE %s: %w", cfg.Workspace, err)
	}
	if !info.IsDir() {
		return Config{}, fmt.Errorf("VIBE_WORKSPACE %s is not a directory", cfg.Workspace)
	}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
