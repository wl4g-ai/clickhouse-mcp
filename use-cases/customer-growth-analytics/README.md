# Customer Growth Analytics

An analyst uses the MCP server to inspect a MergeTree table and query customer growth by region. The use case starts a real ClickHouse server in Docker and connects the production MCP binary over JDBC HTTPS using a fresh local CA.

```text
customer-growth-analytics/
  runner.py                    Build, deploy, seed, verify, and clean up
  docker-compose.yaml          Compose entry point
  deploy/clickhouse/           ClickHouse image, HTTPS config, and SQL fixture
  verifier/jdbc_https.py       MCP requests and expected results
```

Run from the repository root with Docker Compose, Go, Python 3, and OpenSSL available.

```bash
make test-e2e
```

The runner uses the active Docker context. It loads the pinned ClickHouse image with `~/mirror-pull.sh` if the image is missing locally. Each run has its own Compose project with no published ports. The runner removes the project's containers, network, and data volumes when it finishes and leaves the image cached.

GitHub-hosted CI loads the same ClickHouse image from Docker Hub. It also uses `CLICKHOUSE_MCP_E2E_BINARY` to test the binary extracted from the published preview image.

The verifier uses `jdbc:clickhouse:https://localhost/growth` with URL credentials and the default JDBC HTTPS port. It checks schema and MergeTree statistics, the seeded regional totals, rejection of a write in read-only mode, and rejection of the server certificate when its CA is absent from the trust store.

It also queries the same fixture through GNU-style CLI arguments and Streamable HTTP, and checks the HTTP management listener.

The backend test selects one of two profiles and verifies that its env-file password, query limit, and private CA apply to the JDBC HTTPS connection.
