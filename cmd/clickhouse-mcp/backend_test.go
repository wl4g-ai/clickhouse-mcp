package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectedBackendIsIsolated(t *testing.T) {
	clearConfigEnv(t)
	clearBackendEnv(t, "plat-dev", "platuat")
	dir := setTestHome(t)
	path := filepath.Join(dir, "config.yaml")
	envPath := filepath.Join(dir, "override.env")
	config := `logging:
  level: 4
query_timeout: 1s
mcpserver:
  mode: readwrite
backends:
  plat-dev:
    clickhouse_url: localhost:9000
    clickhouse_username: dev-reader
    query_timeout: 5s
    max_rows: 25
    mode: readwrite
  platuat:
    clickhouse_url: jdbc:clickhouse:https://uat.example.com
    clickhouse_username: uat-reader
    clickhouse_database: analytics
    query_timeout: 15s
    max_rows: 50
`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("MCP__BACKENDS__PLATUAT__CLICKHOUSE_PASSWORD=fixture\nMCP__BACKENDS__PLATUAT__MAX_ROWS=75\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLICKHOUSE_USERNAME", "legacy-user")
	t.Setenv("MCP_MAX_ROWS", "1")
	t.Setenv("MCP__BACKENDS__PLATUAT__MAX_ROWS", "100")
	uat, err := loadConfig(path, envPath, "platuat")
	if err != nil {
		t.Fatal(err)
	}
	if uat.ClickHouse.Username != "uat-reader" || uat.ClickHouse.Password != "fixture" || uat.ClickHouse.Database != "analytics" ||
		uat.ClickHouse.QueryTimeout != 15*time.Second || uat.ClickHouse.MaxRows != 100 || uat.Mode != ModeReadOnly || uat.Verbose != 4 {
		t.Fatal("unexpected UAT profile settings")
	}
	t.Setenv("MCP__BACKENDS__PLAT_DEV__CLICKHOUSE_URL", "dev-host:9000")
	dev, err := loadConfig(path, envPath, "plat-dev")
	if err != nil {
		t.Fatal(err)
	}
	if dev.ClickHouse.Addr != "dev-host:9000" || dev.ClickHouse.Password != "" ||
		dev.ClickHouse.QueryTimeout != 5*time.Second || dev.ClickHouse.MaxRows != 25 || dev.Mode != ModeReadWrite {
		t.Fatal("unexpected development profile settings")
	}
	for name, want := range map[string]string{"": "--backend is required", "missing": "unknown backend"} {
		if _, err := loadConfig(path, envPath, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("backend %q: got %v, want %q", name, err, want)
		}
	}
}

func TestExampleConfigLoads(t *testing.T) {
	clearConfigEnv(t)
	clearBackendEnv(t, "local")
	setTestHome(t)
	cfg, err := loadConfig(filepath.Join("..", "..", "etc", "config.example.yaml"), "", "local")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClickHouse.Addr != "localhost:9000" || cfg.ClickHouse.QueryTimeout != 30*time.Second ||
		cfg.ClickHouse.MaxRows != 1000 || cfg.Mode != ModeReadOnly {
		t.Fatal("example did not enable the expected local profile defaults")
	}
}

func TestBackendRejectsSharedEnvironmentPrefix(t *testing.T) {
	file := fileConfig{Backends: map[string]backendConfig{"plat-dev": {}, "plat_dev": {}}}
	if _, err := file.selectBackend("plat-dev", nil); err == nil || !strings.Contains(err.Error(), "same environment prefix") {
		t.Errorf("expected a conflicting backend environment prefix error, got %v", err)
	}
}

func clearBackendEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		prefix := "MCP__BACKENDS__" + backendEnvSegment(name) + "__"
		for _, key := range []string{"CLICKHOUSE_URL", "CLICKHOUSE_USERNAME", "CLICKHOUSE_PASSWORD", "CLICKHOUSE_DATABASE",
			"CLICKHOUSE_TLS_CA_FILE", "CLICKHOUSE_TLS_CLIENT_CERT_FILE", "CLICKHOUSE_TLS_CLIENT_KEY_FILE",
			"QUERY_TIMEOUT", "MAX_ROWS", "MODE"} {
			t.Setenv(prefix+key, "")
		}
	}
}
