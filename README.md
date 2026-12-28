# ClickHouse MCP Server

[![Go Version](https://img.shields.io/badge/go-1.24+-blue.svg)](https://go.dev/dl/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE-MIT)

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
git clone https://github.com/wl4g/clickhouse-mcp.git
cd clickhouse-mcp
make build
```

Or with Docker:

```bash
docker build -t clickhouse-mcp:dev .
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
export CLICKHOUSE_URL='https://clickhouse.example.com:8443/analytics'
```

JDBC URLs default to port `8443` for HTTPS and `8123` for HTTP. Specify the port if your endpoint uses a different one, such as `443` for an HTTPS gateway. HTTPS verifies the server certificate. The optional database path and the `user`, `password`, and `database` query parameters supply connection defaults. Nonempty `CLICKHOUSE_USERNAME`, `CLICKHOUSE_PASSWORD`, and `CLICKHOUSE_DATABASE` values take precedence.

### Connect to Claude Desktop

Add to `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "clickhouse": {
      "command": "/path/to/clickhouse-mcp",
      "env": {
        "CLICKHOUSE_URL": "localhost:9000"
      }
    }
  }
}
```

Restart Claude and ask: "What databases are on this ClickHouse?"

### Run from the command line

```bash
./clickhouse-mcp --transport=stdio
./clickhouse-mcp -t http -p 8080 --metrics-port 9991
./clickhouse-mcp -t cli list
./clickhouse-mcp --transport cli list_tables --database analytics
./clickhouse-mcp -t cli run_query --query='SELECT 1'
./clickhouse-mcp -t cli describe_table --help
```

`stdio` is the default. HTTP mode exposes Streamable MCP at `http://127.0.0.1:8080/mcp`. The management listener serves `/health` and `/metrics` on `127.0.0.1:9991` by default. Set `server.host` or `mgmt.host` in YAML to change the bind address, and `mgmt.enabled: false` to disable the management listener.

| Option | Description |
|---|---|
| `-t`, `--transport` | `stdio`, `http`, or `cli` |
| `-p`, `--port` | HTTP port, default `8080` |
| `--metrics-port` | Management port override. `0` uses `mgmt.port`. |
| `-c`, `--config` | YAML configuration file |
| `-E`, `--env-file` | `KEY=VALUE` environment file |
| `--backend` | Select a connection profile. Required when `backends` are configured. |
| `-v`, `--verbose` | Request and response logging from `0` to `10` for HTTP, stdio, and CLI |
| `-V`, `--version` | Print the version and exit |
| `--print-default-config` | Print the default YAML and exit |
| `-h`, `--help` | Show command or tool help |

Exchange logs go to stderr. `-v 0` disables them. Levels `1–3` report the operation, outcome, and duration. Levels `4–7` add HTTP header names, JSON-RPC request IDs, or CLI argument names. Levels `8–9` add body sizes and HTTP header values with sensitive headers redacted. `-v 10` adds up to 2,048 bytes of preview for each request and response, which can include SQL and query results.

## Configuration

By default, the server reads `~/.clickhouse-mcp/env` and `~/.clickhouse-mcp/config.yaml` if present. On Windows, `~` is `%USERPROFILE%`. Use `--env-file` or `--config` to select a different file. Process environment variables take precedence over the env file, then YAML, then application defaults.

Use [the example configuration](etc/config.example.yaml) or `--print-default-config` to get started. Configure each environment under `backends`, then select a profile when you run the command.

```bash
./clickhouse-mcp --config etc/config.example.yaml --backend local -t cli list_databases
./clickhouse-mcp --config config.yaml --env-file env --backend platuat
```

Each process connects to its selected backend. Run separate instances for different environments. HTTP instances can use distinct `--port` and `--metrics-port` values.

Each backend has its own `clickhouse_url`, credentials, database, `query_timeout`, `max_rows`, and `mode`. Defaults are `30s`, `1000`, and `readonly` for query settings. Use profile-scoped environment variables such as `MCP__BACKENDS__PLATUAT__CLICKHOUSE_PASSWORD` for credentials or `MCP__BACKENDS__PLATUAT__QUERY_TIMEOUT` to override YAML. Environment names use uppercase profile names with hyphens replaced by underscores. `logging.level` sets request tracing when `--verbose` is omitted, and `mcpserver.log_level` controls application logs globally.

HTTPS and JDBC HTTPS use normal certificate verification. A profile can supply `clickhouse_tls_ca_file` to trust an additional PEM CA, and `clickhouse_tls_client_cert_file` and `clickhouse_tls_client_key_file` for client authentication. Those paths are optional.

For existing single-connection configurations, omit `backends` and continue using the `clickhouse` section or the environment variables below. Existing YAML query settings under `mcpserver` or at the root still load in this mode.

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

The Cobra commands, configuration loader, and transport setup live in the command directory. The `mcp` package handles stdio JSON-RPC, and the MCP Go SDK handles Streamable HTTP. All three modes use the same tool registry, read-only SQL guard, and ClickHouse client limits.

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

Every PR runs the use case through the [CI and release workflows](.github/workflows/README.md).

## Limitations

Single node only, so no cluster or replica awareness and no materialized-view discovery. That covers the read-only analytics case this is built for.

## License

The repository includes its [Apache 2.0 license](LICENSE). The imported ClickHouse MCP source retains its original [MIT license and copyright notice](LICENSE-MIT).
