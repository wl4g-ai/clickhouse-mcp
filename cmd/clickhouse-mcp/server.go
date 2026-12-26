package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"github.com/wl4g-ai/clickhouse-mcp/internal/clickhouse"
	"github.com/wl4g-ai/clickhouse-mcp/internal/mcp"
	"github.com/wl4g-ai/clickhouse-mcp/internal/requestlog"
	"github.com/wl4g-ai/clickhouse-mcp/internal/tools"
)

const protocolVersion = "2024-11-05"

func withRegistry(ctx context.Context, cfg *config, logger *slog.Logger, run func(*tools.Registry) error) error {
	logger.Info("connecting to clickhouse", "mode", cfg.Mode)

	client, err := clickhouse.Open(ctx, cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			logger.Warn("close clickhouse", "err", err)
		}
	}()

	registry := newRegistry(client, cfg.Mode == ModeReadOnly)
	logger.Info("clickhouse-mcp ready",
		"version", version,
		"tools", len(registry.Definitions()),
		"query_timeout", cfg.ClickHouse.QueryTimeout,
		"max_rows", cfg.ClickHouse.MaxRows,
	)
	return run(registry)
}

func newRegistry(db clickhouse.Querier, readOnly bool) *tools.Registry {
	registry := tools.NewRegistry()
	registry.Register(&tools.ListDatabases{DB: db})
	registry.Register(&tools.ListTables{DB: db})
	registry.Register(&tools.DescribeTable{DB: db})
	registry.Register(&tools.GetTableStats{DB: db})
	registry.Register(&tools.RunQuery{DB: db, ReadOnly: readOnly})
	return registry
}

func serveStdio(ctx context.Context, registry *tools.Registry, logger *slog.Logger, traffic *requestlog.Logger, in io.Reader, out io.Writer) error {
	server := mcp.NewServer(logger)
	server.SetTrafficLogger(traffic)
	registerHandlers(server, registry, logger)
	return server.Serve(ctx, in, out)
}

func registerHandlers(s *mcp.Server, r *tools.Registry, logger *slog.Logger) {
	s.Handle("initialize", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"protocolVersion": protocolVersion,
			"serverInfo": map[string]string{
				"name":    serverName,
				"version": version,
			},
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
		}, nil
	})

	s.Handle("notifications/initialized", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, nil
	})

	s.Handle("tools/list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"tools": r.Definitions()}, nil
	})

	s.Handle("tools/call", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, mcp.NewErrorf(mcp.CodeInvalidParams, "parse params: %s", err)
		}
		if p.Name == "" {
			return nil, mcp.NewError(mcp.CodeInvalidParams, "missing tool name")
		}
		tool, ok := r.Get(p.Name)
		if !ok {
			return nil, mcp.NewErrorf(mcp.CodeMethodNotFound, "tool not found: %s", p.Name)
		}
		result, err := tool.Call(ctx, p.Arguments)
		if err != nil {
			logger.Warn("tool failed", "tool", p.Name, "err", err)
			return nil, err
		}
		return result, nil
	})
}
