# ClickHouse MCP Server

[![Go Version](https://img.shields.io/badge/go-1.24+-blue.svg)](https://go.dev/dl/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

A [Model Context Protocol](https://modelcontextprotocol.io) server that exposes a ClickHouse instance to MCP-compatible clients (Claude Desktop, Cursor, Continue). Lets an LLM list databases, describe tables, run read-only queries, and surface storage statistics with strict safety limits.

## Features

- Read-only by default; writes require explicit `MCP_MODE=readwrite`.
- SQL safety validator: rejects non-SELECT statements and multi-statement payloads with comment-aware tokenization.
- Per-query timeout and row cap enforced both client-side and via `max_execution_time`.
- Schema introspection: engine, partition/sorting/primary keys, codecs, comments.
- Connection pooling, health checks, graceful shutdown.
- Structured JSON logging via `log/slog`.
- Single static binary, distroless Docker image.

## Tools

| Tool | Required args | Returns |
|---|---|---|
| `list_databases` | none | name, engine, comment per database |
| `list_tables` | `database` | name, engine, rows, size, partition key, sorting key |
| `describe_table` | `database`, `table` | table info plus per-column type, default, codec, key membership |
| `run_query` | `query` | result set as a markdown table; rejects non-SELECT in readonly mode |
| `get_table_stats` | `database`, `table` | row count, disk usage, compression, parts info |

## Quick start

### Build

```bash
git clone https://github.com/TopWent/mcp-clickhouse.git
cd mcp-clickhouse
make build
```

Or with Docker:

```bash
docker build -t mcp-clickhouse:dev .
```

### Configure

```bash
export CLICKHOUSE_URL=localhost:9000
export CLICKHOUSE_USERNAME=default
export CLICKHOUSE_PASSWORD=
export MCP_MODE=readonly
```

For a ClickHouse HTTPS endpoint, set `CLICKHOUSE_URL` to its JDBC URL:

```bash
export CLICKHOUSE_URL='jdbc:clickhouse:https://clickhouse.example.com:8443/analytics'
```

JDBC URLs default to port `8443` for HTTPS and `8123` for HTTP. Specify the port if your endpoint uses a different one, such as `443` for an HTTPS gateway. HTTPS verifies the server certificate. The optional database path and the `user`, `password`, and `database` query parameters supply connection defaults. Nonempty `CLICKHOUSE_USERNAME`, `CLICKHOUSE_PASSWORD`, and `CLICKHOUSE_DATABASE` values take precedence.

### Connect to Claude Desktop

Add to `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "clickhouse": {
      "command": "/path/to/mcp-clickhouse",
      "env": {
        "CLICKHOUSE_URL": "localhost:9000"
      }
    }
  }
}
```

Restart Claude and ask: "What databases are on this ClickHouse?"

## Configuration

| Env var | Default | Description |
|---|---|---|
| `CLICKHOUSE_URL` | required | Native `host:port`, an HTTP(S) URL, or an HTTP(S) JDBC URL |
| `CLICKHOUSE_USERNAME` | `default` | DB username |
| `CLICKHOUSE_PASSWORD` | empty | DB password |
| `CLICKHOUSE_DATABASE` | empty | optional default database |
| `MCP_QUERY_TIMEOUT` | `30s` | per-query timeout |
| `MCP_MAX_ROWS` | `1000` | client-side row cap |
| `MCP_MODE` | `readonly` | `readonly` blocks non-SELECT; `readwrite` for trusted setups |
| `MCP_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

## Architecture

Stateless stdio server. The command directory keeps the CLI entry point, environment configuration, and server setup in separate files. The `mcp` package dispatches JSON-RPC requests to the tools. The `safety` package supplies the read-only SQL guard, and `clickhouse` wraps the driver behind a `Querier` interface and enforces query timeouts and row caps.

## Development

```bash
make test         # unit tests
make test-race    # with race detector
make test-e2e     # JDBC HTTPS against ClickHouse in Docker
make lint         # golangci-lint
make cover        # generate coverage.html
make docker       # build the Docker image
```

The [customer growth analytics use case](use-cases/customer-growth-analytics/README.md) verifies the MCP binary against ClickHouse over JDBC HTTPS.

## Limitations

Single node only, so no cluster or replica awareness and no materialized-view discovery. That covers the read-only analytics case this is built for.

## License

MIT. See [LICENSE](LICENSE).
