package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wl4g-ai/clickhouse-mcp/internal/clickhouse"
	"go.yaml.in/yaml/v3"
)

// Mode controls whether non-SELECT statements are allowed.
type Mode string

const (
	ModeReadOnly  Mode = "readonly"
	ModeReadWrite Mode = "readwrite"
)

// String implements fmt.Stringer.
func (m Mode) String() string { return string(m) }

// IsValid reports whether m is a recognized mode.
func (m Mode) IsValid() bool {
	switch m {
	case ModeReadOnly, ModeReadWrite:
		return true
	}
	return false
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (m *Mode) UnmarshalText(text []byte) error {
	candidate := Mode(text)
	if !candidate.IsValid() {
		return fmt.Errorf("invalid mode %q (allowed: %s, %s)",
			text, ModeReadOnly, ModeReadWrite)
	}
	*m = candidate
	return nil
}

type config struct {
	ClickHouse clickhouse.Config
	Mode       Mode
	LogLevel   slog.Level
	HTTPHost   string
	Mgmt       managementConfig
}

type managementConfig struct {
	Enabled bool   `yaml:"enabled"`
	Host    string `yaml:"host"`
	Port    int    `yaml:"port"`
}

type mcpServerConfig struct {
	QueryTimeout *string `yaml:"query_timeout"`
	MaxRows      *int    `yaml:"max_rows"`
	Mode         *string `yaml:"mode"`
	LogLevel     *string `yaml:"log_level"`
}

type fileConfig struct {
	Server struct {
		Host string `yaml:"host"`
	} `yaml:"server"`
	Mgmt       managementConfig `yaml:"mgmt"`
	ClickHouse struct {
		URL      string `yaml:"url"`
		Username string `yaml:"username"`
		Password string `yaml:"password"`
		Database string `yaml:"database"`
	} `yaml:"clickhouse"`
	MCPServer mcpServerConfig `yaml:"mcpserver"`
}

func defaultConfig() fileConfig {
	timeout, maxRows, mode, logLevel := "30s", 1000, string(ModeReadOnly), "info"
	cfg := fileConfig{
		Mgmt:      managementConfig{Enabled: true, Host: "127.0.0.1", Port: 9991},
		MCPServer: mcpServerConfig{QueryTimeout: &timeout, MaxRows: &maxRows, Mode: &mode, LogLevel: &logLevel},
	}
	cfg.Server.Host = "127.0.0.1"
	return cfg
}

// loadConfig gives the process environment precedence over the env file and YAML.
func loadConfig(configPath, envPath string) (*config, error) {
	file := defaultConfig()
	if err := readYAML(configPath, &file); err != nil {
		return nil, err
	}
	env, err := readEnvFile(envPath)
	if err != nil {
		return nil, err
	}
	cfg := &config{
		ClickHouse: clickhouse.Config{
			Addr:     cmp.Or(env.get("MCP__CLICKHOUSE__URL", "CLICKHOUSE_URL"), file.ClickHouse.URL),
			Username: cmp.Or(env.get("MCP__CLICKHOUSE__USERNAME", "CLICKHOUSE_USERNAME"), file.ClickHouse.Username),
			Password: cmp.Or(env.get("MCP__CLICKHOUSE__PASSWORD", "CLICKHOUSE_PASSWORD"), file.ClickHouse.Password),
			Database: cmp.Or(env.get("MCP__CLICKHOUSE__DATABASE", "CLICKHOUSE_DATABASE"), file.ClickHouse.Database),
		},
		HTTPHost: cmp.Or(env.get("MCP__SERVER__HOST"), file.Server.Host, "127.0.0.1"),
		Mgmt:     file.Mgmt,
	}
	if cfg.ClickHouse.Addr == "" {
		return nil, errors.New("CLICKHOUSE_URL is required")
	}
	settings := file.MCPServer
	timeout := cmp.Or(env.get("MCP__MCPSERVER__QUERY_TIMEOUT", "MCP__QUERY_TIMEOUT", "MCP_QUERY_TIMEOUT"), *settings.QueryTimeout)
	cfg.ClickHouse.QueryTimeout, err = time.ParseDuration(timeout)
	if err != nil {
		return nil, fmt.Errorf("MCP_QUERY_TIMEOUT: %w", err)
	}
	if cfg.ClickHouse.QueryTimeout <= 0 {
		return nil, errors.New("MCP_QUERY_TIMEOUT must be positive")
	}
	maxRows := cmp.Or(env.get("MCP__MCPSERVER__MAX_ROWS", "MCP__MAX_ROWS", "MCP_MAX_ROWS"), strconv.Itoa(*settings.MaxRows))
	cfg.ClickHouse.MaxRows, err = strconv.Atoi(maxRows)
	if err != nil {
		return nil, fmt.Errorf("MCP_MAX_ROWS: %w", err)
	}
	if cfg.ClickHouse.MaxRows <= 0 {
		return nil, errors.New("MCP_MAX_ROWS must be positive")
	}
	mode := cmp.Or(env.get("MCP__MCPSERVER__MODE", "MCP__MODE", "MCP_MODE"), *settings.Mode)
	if err := cfg.Mode.UnmarshalText([]byte(mode)); err != nil {
		return nil, fmt.Errorf("MCP_MODE: %w", err)
	}
	logLevel := cmp.Or(env.get("MCP__MCPSERVER__LOG_LEVEL", "MCP__LOG_LEVEL", "MCP_LOG_LEVEL"), *settings.LogLevel)
	if err := cfg.LogLevel.UnmarshalText([]byte(logLevel)); err != nil {
		return nil, fmt.Errorf("MCP_LOG_LEVEL: %w", err)
	}
	cfg.Mgmt.Host = cmp.Or(env.get("MCP__MGMT__HOST"), cfg.Mgmt.Host, "127.0.0.1")
	cfg.Mgmt.Port, err = strconv.Atoi(cmp.Or(env.get("MCP__MGMT__PORT"), strconv.Itoa(cfg.Mgmt.Port)))
	if err != nil || cfg.Mgmt.Port < 0 || cfg.Mgmt.Port > 65535 {
		return nil, errors.New("mgmt.port must be between 0 and 65535")
	}
	if enabled := env.get("MCP__MGMT__ENABLED"); enabled != "" {
		cfg.Mgmt.Enabled, err = strconv.ParseBool(enabled)
		if err != nil {
			return nil, fmt.Errorf("MCP__MGMT__ENABLED: %w", err)
		}
	}
	return cfg, nil
}

func openConfigFile(path, defaultName string) (*os.File, error) {
	if path != "" {
		return os.Open(path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil
	}
	file, err := os.Open(filepath.Join(home, ".clickhouse-mcp", defaultName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return file, err
}

func readYAML(path string, cfg *fileConfig) error {
	file, err := openConfigFile(path, "config.yaml")
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	if file == nil {
		return nil
	}
	defer file.Close()
	defaults := cfg.MCPServer
	cfg.MCPServer = mcpServerConfig{}
	// Accept legacy top-level options while giving the nested section priority.
	document := struct {
		Config *fileConfig     `yaml:",inline"`
		Legacy mcpServerConfig `yaml:",inline"`
	}{Config: cfg}
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("parse config %s: %w", file.Name(), err)
	}
	current, legacy := cfg.MCPServer, document.Legacy
	cfg.MCPServer = mcpServerConfig{
		QueryTimeout: cmp.Or(current.QueryTimeout, legacy.QueryTimeout, defaults.QueryTimeout),
		MaxRows:      cmp.Or(current.MaxRows, legacy.MaxRows, defaults.MaxRows),
		Mode:         cmp.Or(current.Mode, legacy.Mode, defaults.Mode),
		LogLevel:     cmp.Or(current.LogLevel, legacy.LogLevel, defaults.LogLevel),
	}
	return nil
}

type envFile map[string]string

func (env envFile) get(keys ...string) string {
	for _, key := range keys {
		if value := os.Getenv(key); value != "" {
			return value
		}
	}
	for _, key := range keys {
		if value := env[key]; value != "" {
			return value
		}
	}
	return ""
}

func readEnvFile(path string) (envFile, error) {
	file, err := openConfigFile(path, "env")
	if err != nil {
		return nil, fmt.Errorf("read env file: %w", err)
	}
	if file == nil {
		return nil, nil
	}
	defer file.Close()
	values := make(envFile)
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		entry := scanner.Text()
		if trimmed := strings.TrimSpace(entry); trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" || strings.IndexFunc(key, func(r rune) bool {
			return r != '_' && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9')
		}) >= 0 {
			return nil, fmt.Errorf("invalid env assignment on line %d", line)
		}
		if strings.HasPrefix(value, `"`) {
			value, err = strconv.Unquote(value)
			if err != nil {
				return nil, fmt.Errorf("invalid quoted env value on line %d", line)
			}
		}
		values[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read env file: %w", err)
	}
	return values, nil
}
