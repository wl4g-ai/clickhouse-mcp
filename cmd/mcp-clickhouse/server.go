package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"github.com/TopWent/mcp-clickhouse/internal/clickhouse"
	"github.com/TopWent/mcp-clickhouse/internal/mcp"
	"github.com/TopWent/mcp-clickhouse/internal/tools"
)

const protocolVersion = "2024-11-05"

// run connects to ClickHouse and serves MCP over the provided streams.
func run(ctx context.Context, cfg *config, logger *slog.Logger, in io.Reader, out io.Writer) error {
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

	registry := tools.NewRegistry()
	registry.Register(&tools.ListDatabases{DB: client})
	registry.Register(&tools.ListTables{DB: client})
	registry.Register(&tools.DescribeTable{DB: client})
	registry.Register(&tools.GetTableStats{DB: client})
	registry.Register(&tools.RunQuery{DB: client, ReadOnly: cfg.Mode == ModeReadOnly})

	server := mcp.NewServer(logger)
	registerHandlers(server, registry, logger)

	logger.Info("mcp-clickhouse ready",
		"version", version,
		"tools", len(registry.Definitions()),
		"query_timeout", cfg.ClickHouse.QueryTimeout,
		"max_rows", cfg.ClickHouse.MaxRows,
	)

	return server.Serve(ctx, in, out)
}

func registerHandlers(s *mcp.Server, r *tools.Registry, logger *slog.Logger) {
	s.Handle("initialize", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"protocolVersion": protocolVersion,
			"serverInfo": map[string]string{
				"name":    "mcp-clickhouse",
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
