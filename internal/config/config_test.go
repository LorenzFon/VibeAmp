package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, key := range []string{"VIBE_BIN", "VIBE_WORKSPACE", "VIBE_HOME", "VIBE_STATE_DIR", "VIBE_MODEL", "VIBE_READ_ONLY", "VIBE_MAX_TURNS", "VIBE_TIME_LIMIT", "VIBE_MCP_HTTP", "VIBE_MCP_TOKEN"} {
		t.Setenv(key, "")
	}

	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VibeBin != "vibe" {
		t.Errorf("bin = %q", cfg.VibeBin)
	}
	if cfg.Workspace != dir {
		t.Errorf("workspace = %q, want cwd %q", cfg.Workspace, dir)
	}
	if cfg.MaxConcurrent != 5 {
		t.Errorf("max concurrent = %d, want 5", cfg.MaxConcurrent)
	}
	if cfg.MaxTurns != 12 || cfg.TimeLimit != 15*time.Minute {
		t.Errorf("limits = %d turns / %s", cfg.MaxTurns, cfg.TimeLimit)
	}
	if cfg.ReadOnly || cfg.Token != "" {
		t.Errorf("unexpected flags: %+v", cfg)
	}
}

func TestOverrides(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VIBE_WORKSPACE", dir)
	t.Setenv("VIBE_HOME", filepath.Join(dir, "home"))
	t.Setenv("VIBE_READ_ONLY", "true")
	t.Setenv("VIBE_MAX_TURNS", "30")
	t.Setenv("VIBE_TIME_LIMIT", "120")
	t.Setenv("VIBE_MCP_TOKEN", "secret")

	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ReadOnly || cfg.MaxTurns != 30 || cfg.TimeLimit != 120*time.Second || cfg.Token != "secret" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.StateDir != cfg.VibeHome {
		t.Errorf("state dir = %q, want vibe home %q", cfg.StateDir, cfg.VibeHome)
	}
}

func TestInvalidValues(t *testing.T) {
	t.Setenv("VIBE_WORKSPACE", t.TempDir())
	for _, tc := range []struct{ key, value string }{
		{"VIBE_READ_ONLY", "maybe"},
		{"VIBE_MAX_TURNS", "0"},
		{"VIBE_MAX_TURNS", "61"},
		{"VIBE_TIME_LIMIT", "10"},
		{"VIBE_MAX_CONCURRENT", "0"},
		{"VIBE_MAX_CONCURRENT", "17"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := FromEnv(); err == nil {
				t.Fatalf("%s=%s accepted", tc.key, tc.value)
			}
			os.Unsetenv(tc.key)
		})
	}
}

func TestMissingWorkspace(t *testing.T) {
	t.Setenv("VIBE_WORKSPACE", filepath.Join(t.TempDir(), "missing"))
	if _, err := FromEnv(); err == nil {
		t.Fatal("missing workspace accepted")
	}
}
