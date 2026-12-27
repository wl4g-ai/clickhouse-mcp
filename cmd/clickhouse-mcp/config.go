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
	Backend    string
	Mode       Mode
	LogLevel   slog.Level
	Verbose    int
	HTTPHost   string
	Mgmt       managementConfig
}

type managementConfig struct {
	Enabled bool   `yaml:"enabled"`
	Host    string `yaml:"host"`
	Port    int    `yaml:"port"`
}

type querySettings struct {
	QueryTimeout *string `yaml:"query_timeout,omitempty"`
	MaxRows      *int    `yaml:"max_rows,omitempty"`
	Mode         *string `yaml:"mode,omitempty"`
}

func defaultQuerySettings() querySettings {
	timeout, maxRows, mode := "30s", 1000, string(ModeReadOnly)
	return querySettings{QueryTimeout: &timeout, MaxRows: &maxRows, Mode: &mode}
}

func (q querySettings) withDefaults(fallback querySettings) querySettings {
	return querySettings{
		QueryTimeout: cmp.Or(q.QueryTimeout, fallback.QueryTimeout),
		MaxRows:      cmp.Or(q.MaxRows, fallback.MaxRows),
		Mode:         cmp.Or(q.Mode, fallback.Mode),
	}
}

type mcpServerConfig struct {
	Query    querySettings `yaml:",inline"`
	LogLevel *string       `yaml:"log_level,omitempty"`
}

type fileConfig struct {
	Server struct {
		Host string `yaml:"host"`
	} `yaml:"server"`
	Logging struct {
		Level int `yaml:"level"`
	} `yaml:"logging"`
	Mgmt       managementConfig `yaml:"mgmt"`
	ClickHouse struct {
		URL      string `yaml:"url"`
		Username string `yaml:"username"`
		Password string `yaml:"password"`
		Database string `yaml:"database"`
	} `yaml:"clickhouse,omitempty"`
	Backends  map[string]backendConfig `yaml:"backends,omitempty"`
	MCPServer mcpServerConfig          `yaml:"mcpserver"`
}

func defaultConfig() fileConfig {
	logLevel := "info"
	cfg := fileConfig{
		Mgmt:      managementConfig{Enabled: true, Host: "127.0.0.1", Port: 9991},
		MCPServer: mcpServerConfig{Query: defaultQuerySettings(), LogLevel: &logLevel},
	}
	cfg.Server.Host = "127.0.0.1"
	return cfg
}

func defaultProfileConfig() fileConfig {
	cfg := defaultConfig()
	cfg.Backends = map[string]backendConfig{"local": {URL: "localhost:9000", Query: cfg.MCPServer.Query}}
	cfg.MCPServer.Query = querySettings{}
	return cfg
}

// loadConfig gives the process environment precedence over the env file and YAML.
func loadConfig(configPath, envPath, backendName string) (*config, error) {
	file := defaultConfig()
	if err := readYAML(configPath, &file); err != nil {
		return nil, err
	}
	env, err := readEnvFile(envPath)
	if err != nil {
		return nil, err
	}
	backend, err := file.selectBackend(backendName, env)
	if err != nil {
		return nil, err
	}
	cfg := &config{
		ClickHouse: backend.connection,
		Backend:    backendName,
		HTTPHost:   cmp.Or(env.get("MCP__SERVER__HOST"), file.Server.Host, "127.0.0.1"),
		Mgmt:       file.Mgmt,
	}
	queryKey := func(key string) string {
		if backendName != "" {
			return "backends." + backendName + "." + key
		}
		return "MCP_" + strings.ToUpper(key)
	}
	settings := backend.query
	timeout := cmp.Or(backend.queryEnv(env, "QUERY_TIMEOUT"), *settings.QueryTimeout)
	cfg.ClickHouse.QueryTimeout, err = time.ParseDuration(timeout)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", queryKey("query_timeout"), err)
	}
	if cfg.ClickHouse.QueryTimeout <= 0 {
		return nil, fmt.Errorf("%s must be positive", queryKey("query_timeout"))
	}
	maxRows := cmp.Or(backend.queryEnv(env, "MAX_ROWS"), strconv.Itoa(*settings.MaxRows))
	cfg.ClickHouse.MaxRows, err = strconv.Atoi(maxRows)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", queryKey("max_rows"), err)
	}
	if cfg.ClickHouse.MaxRows <= 0 {
		return nil, fmt.Errorf("%s must be positive", queryKey("max_rows"))
	}
	mode := cmp.Or(backend.queryEnv(env, "MODE"), *settings.Mode)
	if err := cfg.Mode.UnmarshalText([]byte(mode)); err != nil {
		return nil, fmt.Errorf("%s: %w", queryKey("mode"), err)
	}
	logLevel := cmp.Or(env.get("MCP__MCPSERVER__LOG_LEVEL", "MCP__LOG_LEVEL", "MCP_LOG_LEVEL"), *file.MCPServer.LogLevel)
	if err := cfg.LogLevel.UnmarshalText([]byte(logLevel)); err != nil {
		return nil, fmt.Errorf("MCP_LOG_LEVEL: %w", err)
	}
	cfg.Verbose, err = strconv.Atoi(cmp.Or(env.get("MCP__LOGGING__LEVEL"), strconv.Itoa(file.Logging.Level)))
	if err != nil || cfg.Verbose < 0 || cfg.Verbose > 10 {
		return nil, errors.New("logging.level must be between 0 and 10")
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
		Query:    current.Query.withDefaults(legacy.Query).withDefaults(defaults.Query),
		LogLevel: cmp.Or(current.LogLevel, legacy.LogLevel, defaults.LogLevel),
	}
	return nil
}

type envFile map[string]string

func validEnvKey(key string) bool {
	return key != "" && strings.IndexFunc(key, func(r rune) bool {
		return r != '_' && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9')
	}) < 0
}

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
		if !ok || !validEnvKey(key) {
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
