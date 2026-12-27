package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestMode_IsValid(t *testing.T) {
	cases := []struct {
		mode  Mode
		valid bool
	}{
		{ModeReadOnly, true},
		{ModeReadWrite, true},
		{Mode(""), false},
		{Mode("readonly "), false},
		{Mode("READONLY"), false},
		{Mode("rw"), false},
	}
	for _, tc := range cases {
		if got := tc.mode.IsValid(); got != tc.valid {
			t.Errorf("Mode(%q).IsValid() = %v, want %v", tc.mode, got, tc.valid)
		}
	}
}

func TestMode_String(t *testing.T) {
	if got := ModeReadOnly.String(); got != "readonly" {
		t.Errorf("ModeReadOnly.String() = %q, want %q", got, "readonly")
	}
	if got := ModeReadWrite.String(); got != "readwrite" {
		t.Errorf("ModeReadWrite.String() = %q, want %q", got, "readwrite")
	}
}

func TestMode_UnmarshalText(t *testing.T) {
	cases := []struct {
		input   string
		want    Mode
		wantErr bool
	}{
		{"readonly", ModeReadOnly, false},
		{"readwrite", ModeReadWrite, false},
		{"", Mode(""), true},
		{"unknown", Mode(""), true},
		{"READONLY", Mode(""), true},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			var m Mode
			err := m.UnmarshalText([]byte(tc.input))
			if (err != nil) != tc.wantErr {
				t.Fatalf("UnmarshalText(%q) err = %v, wantErr = %v", tc.input, err, tc.wantErr)
			}
			if m != tc.want {
				t.Errorf("UnmarshalText(%q) m = %q, want %q", tc.input, m, tc.want)
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	setTestHome(t)
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string // substring match; empty means success expected
		check   func(t *testing.T, c *config)
	}{
		{
			name: "defaults applied with only required URL",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
			},
			check: func(t *testing.T, c *config) {
				if c.ClickHouse.Addr != "http://localhost:8123" {
					t.Errorf("URL = %q", c.ClickHouse.Addr)
				}
				if c.ClickHouse.Username != "" {
					t.Errorf("username override = %q, want empty", c.ClickHouse.Username)
				}
				if c.ClickHouse.QueryTimeout != 30*time.Second {
					t.Errorf("timeout default = %s", c.ClickHouse.QueryTimeout)
				}
				if c.ClickHouse.MaxRows != 1000 {
					t.Errorf("max rows default = %d", c.ClickHouse.MaxRows)
				}
				if c.Mode != ModeReadOnly {
					t.Errorf("mode default = %s", c.Mode)
				}
				if c.LogLevel != slog.LevelInfo {
					t.Errorf("log level default = %s", c.LogLevel)
				}
			},
		},
		{
			name:    "missing URL returns clear error",
			env:     map[string]string{},
			wantErr: "CLICKHOUSE_URL is required",
		},
		{
			name: "unparseable timeout",
			env: map[string]string{
				"CLICKHOUSE_URL":    "http://localhost:8123",
				"MCP_QUERY_TIMEOUT": "not-a-duration",
			},
			wantErr: "MCP_QUERY_TIMEOUT",
		},
		{
			name: "negative timeout rejected",
			env: map[string]string{
				"CLICKHOUSE_URL":    "http://localhost:8123",
				"MCP_QUERY_TIMEOUT": "-1s",
			},
			wantErr: "must be positive",
		},
		{
			name: "zero timeout rejected",
			env: map[string]string{
				"CLICKHOUSE_URL":    "http://localhost:8123",
				"MCP_QUERY_TIMEOUT": "0s",
			},
			wantErr: "must be positive",
		},
		{
			name: "non-numeric max rows",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_MAX_ROWS":   "abc",
			},
			wantErr: "MCP_MAX_ROWS",
		},
		{
			name: "zero max rows rejected",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_MAX_ROWS":   "0",
			},
			wantErr: "must be positive",
		},
		{
			name: "negative max rows rejected",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_MAX_ROWS":   "-5",
			},
			wantErr: "must be positive",
		},
		{
			name: "unknown mode",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_MODE":       "yolo",
			},
			wantErr: "MCP_MODE",
		},
		{
			name: "readwrite mode is honored",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_MODE":       "readwrite",
			},
			check: func(t *testing.T, c *config) {
				if c.Mode != ModeReadWrite {
					t.Errorf("Mode = %s, want readwrite", c.Mode)
				}
			},
		},
		{
			name: "unknown log level",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_LOG_LEVEL":  "verbose",
			},
			wantErr: "MCP_LOG_LEVEL",
		},
		{
			name: "debug log level is honored",
			env: map[string]string{
				"CLICKHOUSE_URL": "http://localhost:8123",
				"MCP_LOG_LEVEL":  "debug",
			},
			check: func(t *testing.T, c *config) {
				if c.LogLevel != slog.LevelDebug {
					t.Errorf("LogLevel = %s, want debug", c.LogLevel)
				}
			},
		},
		{
			name: "credentials propagated",
			env: map[string]string{
				"CLICKHOUSE_URL":      "http://chnode:8123",
				"CLICKHOUSE_USERNAME": "analytics_ro",
				"CLICKHOUSE_PASSWORD": "s3cret",
			},
			check: func(t *testing.T, c *config) {
				if c.ClickHouse.Username != "analytics_ro" {
					t.Errorf("Username = %q", c.ClickHouse.Username)
				}
				if c.ClickHouse.Password != "s3cret" {
					t.Errorf("Password not propagated")
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			cfg, err := loadConfig("", "", "")

			switch {
			case tc.wantErr != "" && err == nil:
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			}

			if tc.check != nil {
				if cfg == nil {
					t.Fatal("config is nil but no error was returned")
				}
				tc.check(t, cfg)
			}
		})
	}
}

func TestLoadConfigDefaultFiles(t *testing.T) {
	clearConfigEnv(t)
	dir := filepath.Join(setTestHome(t), ".clickhouse-mcp")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("clickhouse:\n  url: yaml-host:9000\n  database: metrics\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), []byte("CLICKHOUSE_URL=env-host:9000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClickHouse.Addr != "env-host:9000" || cfg.ClickHouse.Database != "metrics" {
		t.Errorf("unexpected settings from the default env and YAML files: URL=%q database=%q", cfg.ClickHouse.Addr, cfg.ClickHouse.Database)
	}
}

func TestLoadConfigMissingExplicitFile(t *testing.T) {
	missing := t.TempDir()
	setTestHome(t)
	for _, paths := range [][2]string{{filepath.Join(missing, "config.yaml"), ""}, {"", filepath.Join(missing, "env")}} {
		if _, err := loadConfig(paths[0], paths[1], ""); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("loadConfig(%q, %q) error = %v, want file not found", paths[0], paths[1], err)
		}
	}
}

func TestLoadConfigFilesPrecedence(t *testing.T) {
	clearConfigEnv(t)
	dir := setTestHome(t)
	defaultDir := filepath.Join(dir, ".clickhouse-mcp")
	if err := os.Mkdir(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "config.yaml"), []byte("invalid_yaml_setting: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "env"), []byte("invalid environment assignment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	envPath := filepath.Join(dir, "settings.env")
	yaml := `clickhouse:
  url: yaml-host:9000
  username: file-reader
  database: metrics
query_timeout: 15s
mgmt:
  enabled: false
  port: 9191
`
	if err := os.WriteFile(configPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("MCP__CLICKHOUSE__URL=env-file-host:9000\nCLICKHOUSE_USERNAME=env-reader\nCLICKHOUSE_PASSWORD=\"fixture password\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLICKHOUSE_URL", "process-host:9000")
	cfg, err := loadConfig(configPath, envPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClickHouse.Addr != "process-host:9000" || cfg.ClickHouse.Username != "env-reader" ||
		cfg.ClickHouse.Password != "fixture password" || cfg.ClickHouse.Database != "metrics" {
		t.Error("unexpected ClickHouse settings after applying configuration precedence")
	}
	if cfg.ClickHouse.QueryTimeout != 15*time.Second || cfg.ClickHouse.MaxRows != 1000 || cfg.Mgmt.Enabled || cfg.Mgmt.Port != 9191 {
		t.Error("unexpected YAML settings or application defaults")
	}
}

func TestLoadNestedMCPServerConfig(t *testing.T) {
	clearConfigEnv(t)
	path := filepath.Join(setTestHome(t), "config.yaml")
	data := `clickhouse:
  url: yaml-host:9000
query_timeout: 10s
mode: readwrite
mcpserver:
  query_timeout: 15s
  max_rows: 200
  log_level: warn
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_MAX_ROWS", "300")
	t.Setenv("MCP__MCPSERVER__MAX_ROWS", "400")
	cfg, err := loadConfig(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClickHouse.QueryTimeout != 15*time.Second || cfg.ClickHouse.MaxRows != 400 ||
		cfg.Mode != ModeReadWrite || cfg.LogLevel != slog.LevelWarn {
		t.Error("unexpected settings after applying nested YAML and environment overrides")
	}
}

func TestPrintDefaultConfigOrder(t *testing.T) {
	cmd, err := newCommand()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"--print-default-config"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(output.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	sectionKeys := func(node *yaml.Node) []string {
		keys := make([]string, 0, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			keys = append(keys, node.Content[i].Value)
		}
		return keys
	}
	root := document.Content[0]
	if sections := sectionKeys(root); !slices.Equal(sections, []string{"server", "logging", "mgmt", "backends", "mcpserver"}) {
		t.Fatalf("default section order = %v", sections)
	}
	last := root.Content[len(root.Content)-1]
	if keys := sectionKeys(last); !slices.Equal(keys, []string{"log_level"}) {
		t.Errorf("mcpserver keys = %v", keys)
	}
	var config fileConfig
	if err := yaml.Unmarshal(output.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	local, ok := config.Backends["local"]
	if !ok || local.URL != "localhost:9000" || local.Query.QueryTimeout == nil || *local.Query.QueryTimeout != "30s" ||
		local.Query.MaxRows == nil || *local.Query.MaxRows != 1000 || local.Query.Mode == nil || *local.Query.Mode != "readonly" {
		t.Errorf("unexpected local backend defaults: %s", &output)
	}
}

func setTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CLICKHOUSE_URL",
		"CLICKHOUSE_USERNAME",
		"CLICKHOUSE_PASSWORD",
		"CLICKHOUSE_DATABASE",
		"MCP_QUERY_TIMEOUT",
		"MCP_MAX_ROWS",
		"MCP_MODE",
		"MCP_LOG_LEVEL",
		"MCP__CLICKHOUSE__URL",
		"MCP__CLICKHOUSE__USERNAME",
		"MCP__CLICKHOUSE__PASSWORD",
		"MCP__CLICKHOUSE__DATABASE",
		"MCP__QUERY_TIMEOUT",
		"MCP__MAX_ROWS",
		"MCP__MODE",
		"MCP__LOG_LEVEL",
		"MCP__MCPSERVER__QUERY_TIMEOUT",
		"MCP__MCPSERVER__MAX_ROWS",
		"MCP__MCPSERVER__MODE",
		"MCP__MCPSERVER__LOG_LEVEL",
		"MCP__SERVER__HOST",
		"MCP__LOGGING__LEVEL",
		"MCP__MGMT__ENABLED",
		"MCP__MGMT__HOST",
		"MCP__MGMT__PORT",
	} {
		t.Setenv(key, "")
	}
}
