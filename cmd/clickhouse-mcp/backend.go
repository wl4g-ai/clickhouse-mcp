package main

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/wl4g-ai/clickhouse-mcp/internal/clickhouse"
)

type backendConfig struct {
	URL            string        `yaml:"clickhouse_url"`
	Username       string        `yaml:"clickhouse_username,omitempty"`
	Password       string        `yaml:"clickhouse_password,omitempty"`
	Database       string        `yaml:"clickhouse_database,omitempty"`
	CAFile         string        `yaml:"clickhouse_tls_ca_file,omitempty"`
	ClientCertFile string        `yaml:"clickhouse_tls_client_cert_file,omitempty"`
	ClientKeyFile  string        `yaml:"clickhouse_tls_client_key_file,omitempty"`
	Query          querySettings `yaml:",inline"`
}

type selectedBackend struct {
	connection clickhouse.Config
	query      querySettings
	envPrefix  string
}

func (b selectedBackend) queryEnv(env envFile, key string) string {
	if b.envPrefix != "" {
		return env.get(b.envPrefix + key)
	}
	return env.get("MCP__MCPSERVER__"+key, "MCP__"+key, "MCP_"+key)
}

func (cfg fileConfig) selectBackend(name string, env envFile) (selectedBackend, error) {
	if len(cfg.Backends) == 0 && name == "" {
		connection := clickhouse.Config{
			Addr:     cmp.Or(env.get("MCP__CLICKHOUSE__URL", "CLICKHOUSE_URL"), cfg.ClickHouse.URL),
			Username: cmp.Or(env.get("MCP__CLICKHOUSE__USERNAME", "CLICKHOUSE_USERNAME"), cfg.ClickHouse.Username),
			Password: cmp.Or(env.get("MCP__CLICKHOUSE__PASSWORD", "CLICKHOUSE_PASSWORD"), cfg.ClickHouse.Password),
			Database: cmp.Or(env.get("MCP__CLICKHOUSE__DATABASE", "CLICKHOUSE_DATABASE"), cfg.ClickHouse.Database),
		}
		if connection.Addr == "" {
			return selectedBackend{}, errors.New("CLICKHOUSE_URL is required")
		}
		return selectedBackend{connection: connection, query: cfg.MCPServer.Query}, nil
	}

	backend, ok := cfg.Backends[name]
	if name == "" || !ok {
		names := strings.Join(slices.Sorted(maps.Keys(cfg.Backends)), ", ")
		if name == "" {
			return selectedBackend{}, fmt.Errorf("--backend is required when backends are configured (available: %s)", names)
		}
		if names == "" {
			return selectedBackend{}, fmt.Errorf("unknown backend %q (no backends configured)", name)
		}
		return selectedBackend{}, fmt.Errorf("unknown backend %q (available: %s)", name, names)
	}

	segment := backendEnvSegment(name)
	if !validEnvKey(segment) || strings.Contains(segment, "__") {
		return selectedBackend{}, fmt.Errorf("invalid backend name %q for environment binding", name)
	}
	for other := range cfg.Backends {
		if other != name && backendEnvSegment(other) == segment {
			return selectedBackend{}, fmt.Errorf("backends %q and %q share the same environment prefix", name, other)
		}
	}
	prefix := "MCP__BACKENDS__" + segment + "__"
	value := func(key, fallback string) string { return cmp.Or(env.get(prefix+key), fallback) }
	connection := clickhouse.Config{
		Addr:     value("CLICKHOUSE_URL", backend.URL),
		Username: value("CLICKHOUSE_USERNAME", backend.Username),
		Password: value("CLICKHOUSE_PASSWORD", backend.Password),
		Database: value("CLICKHOUSE_DATABASE", backend.Database),
		TLS: clickhouse.TLSConfig{
			CAFile:         value("CLICKHOUSE_TLS_CA_FILE", backend.CAFile),
			ClientCertFile: value("CLICKHOUSE_TLS_CLIENT_CERT_FILE", backend.ClientCertFile),
			ClientKeyFile:  value("CLICKHOUSE_TLS_CLIENT_KEY_FILE", backend.ClientKeyFile),
		},
	}
	if connection.Addr == "" {
		return selectedBackend{}, fmt.Errorf("backends.%s.clickhouse_url is required", name)
	}
	return selectedBackend{connection: connection, query: backend.Query.withDefaults(defaultQuerySettings()), envPrefix: prefix}, nil
}

func backendEnvSegment(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}
