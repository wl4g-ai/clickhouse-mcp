"""Verify JDBC HTTPS through the stdio, CLI, and Streamable HTTP modes."""

import json
from time import monotonic, sleep
from urllib.parse import urlencode


def rpc(request_id, method, **params):
    return {"jsonrpc": "2.0", "id": request_id, "method": method, "params": params}


def call(request_id, tool, **arguments):
    return rpc(request_id, "tools/call", name=tool, arguments=arguments)


def result_text(response):
    if "error" in response:
        raise ValueError(f"MCP request {response['id']} failed: {response['error']}")
    result = response["result"]
    return "\n".join(item["text"] for item in result["content"] if item["type"] == "text")


def verify(compose, username, password):
    params = urlencode({"user": username, "password": password})
    address = "jdbc:clickhouse:https://localhost/growth?" + params
    lookup = {"database": "growth", "table": "customer_growth"}
    requests = [
        rpc(1, "initialize"),
        rpc(2, "tools/list"),
        call(3, "list_tables", database="growth"),
        call(4, "describe_table", **lookup),
        call(5, "get_table_stats", **lookup),
        call(6, "run_query", query="SELECT currentDatabase() AS db, region, sum(new_customers) AS total "
                                   "FROM customer_growth GROUP BY region ORDER BY region"),
        call(7, "run_query", query="INSERT INTO customer_growth VALUES ('east', 100)"),
        call(8, "run_query", query="SELECT count() AS row_count FROM customer_growth"),
    ]
    payload = "\n".join(json.dumps(request) for request in requests) + "\n"

    def run_mcp(*args, cert_file="/opt/e2e/ca.crt", detached=False, **kwargs):
        return compose(
            "exec", "--detach" if detached else "-T",
            "-e", f"CLICKHOUSE_URL={address}", "-e", "CLICKHOUSE_USERNAME=",
            "-e", "CLICKHOUSE_PASSWORD=", "-e", "CLICKHOUSE_DATABASE=", "-e", "MCP_MODE=readonly",
            "-e", f"SSL_CERT_FILE={cert_file}", "clickhouse", "/opt/e2e/clickhouse-mcp", *args,
            capture_output=True, **kwargs,
        )

    process = run_mcp("--transport=stdio", "-v10", input=payload)
    if process.returncode:
        raise RuntimeError(process.stderr.strip())
    if password in process.stderr or params.partition("password=")[2] in process.stderr:
        raise RuntimeError("The MCP logs contain test credentials")
    if '"transport":"stdio"' not in process.stderr or '"response_body"' not in process.stderr:
        raise RuntimeError("The stdio exchange log is missing from stderr")

    try:
        responses = [json.loads(line) for line in process.stdout.splitlines()]
        if [response["id"] for response in responses] != list(range(1, 9)):
            raise ValueError("unexpected MCP response IDs")
        if responses[0]["result"]["serverInfo"]["name"] != "clickhouse-mcp":
            raise ValueError("unexpected server name")
        tools = {tool["name"] for tool in responses[1]["result"]["tools"]}
        if not {"list_tables", "describe_table", "get_table_stats", "run_query"} <= tools:
            raise ValueError("expected analytics tools were missing")
        if "customer_growth" not in result_text(responses[2]):
            raise ValueError("the fixture table was missing")
        description = result_text(responses[3])
        customer_column = next((line for line in description.splitlines()
                                if line.startswith("| new_customers |")), "")
        if "| codec_expression |" not in description or "ZSTD(1)" not in customer_column:
            raise ValueError("the fixture column or its compression codec was missing")
        stats = result_text(responses[4])
        if "| rows |" not in stats or "| 3 |" not in stats:
            raise ValueError("unexpected MergeTree statistics")
        totals = result_text(responses[5])
        if "| growth | east | 17 |" not in totals or "| growth | west | 8 |" not in totals:
            raise ValueError("unexpected customer totals or default database")
        if not responses[6]["result"].get("isError") or "query rejected" not in result_text(responses[6]):
            raise ValueError("the MCP read-only guard did not reject the insert")
        if "| 3 |" not in result_text(responses[7]):
            raise ValueError("unexpected row count after the rejected write")
    except (KeyError, TypeError, ValueError) as error:
        raise RuntimeError(f"{error}\nMCP responses:\n{process.stdout}") from error

    untrusted = run_mcp(cert_file="/dev/null", input=payload)
    if untrusted.returncode != 1 or "certificate signed by unknown authority" not in untrusted.stderr:
        raise RuntimeError(f"The connection should reject the untrusted certificate\n{untrusted.stderr}")

    print("PASS: stdio JDBC HTTPS authentication, analytics, read-only guard, and certificate verification")

    cli = run_mcp("-t", "cli", "-v10", "run_query", "--query=SELECT count() AS row_count FROM customer_growth")
    if cli.returncode or "| 3 |" not in cli.stdout:
        raise RuntimeError(f"CLI query failed\n{cli.stderr}\n{cli.stdout}")
    if '"transport":"cli"' not in cli.stderr or '"response_body"' not in cli.stderr:
        raise RuntimeError("The CLI exchange log is missing from stderr")
    print("PASS: CLI query with GNU-style tool flags")

    verify_backend(compose, username, password)

    started = run_mcp("-t", "http", "-p", "18080", "--metrics-port=19991", "-v10", detached=True)
    if started.returncode:
        raise RuntimeError(f"HTTP server failed to start\n{started.stderr}")
    verify_http(compose)


def verify_backend(compose, username, password):
    config_path = "/tmp/clickhouse-mcp-profiles.yaml"
    env_path = "/tmp/clickhouse-mcp-profiles.env"
    config = {"backends": {
        "local": {"clickhouse_url": "localhost:1"},
        "analytics": {
            "clickhouse_url": "jdbc:clickhouse:https://localhost",
            "clickhouse_username": username,
            "clickhouse_database": "growth",
            "clickhouse_tls_ca_file": "/opt/e2e/ca.crt",
            "query_timeout": "10s",
            "max_rows": 1,
        },
    }}
    for path, content in ((config_path, json.dumps(config)),
                          (env_path, f"MCP__BACKENDS__ANALYTICS__CLICKHOUSE_PASSWORD={password}\n")):
        compose("exec", "-T", "clickhouse", "sh", "-c", 'cat > "$1"', "sh", path,
                input=content, check=True)

    def run_profile(*args):
        return compose("exec", "-T", "-e", "SSL_CERT_FILE=/dev/null", "-e", "CLICKHOUSE_URL=localhost:1",
                       "-e", "CLICKHOUSE_USERNAME=legacy", "-e", "CLICKHOUSE_PASSWORD=legacy",
                       "clickhouse", "/opt/e2e/clickhouse-mcp", "--config", config_path,
                       "--env-file", env_path, "-t", "cli", "run_query",
                       "--query=SELECT currentDatabase() AS db, region FROM customer_growth ORDER BY region",
                       *args, capture_output=True)

    missing = run_profile()
    if not missing.returncode or "--backend is required" not in missing.stderr:
        raise RuntimeError(f"A connection should require --backend with profiles\n{missing.stderr}")

    selected = run_profile("--backend", "analytics")
    if selected.returncode or "| growth | east |" not in selected.stdout or "truncated to 1 rows" not in selected.stdout:
        raise RuntimeError(f"Backend selection or private CA verification failed\n{selected.stderr}\n{selected.stdout}")
    print("PASS: explicit backend selection, profile-scoped credentials and query limits, and private CA verification")


def verify_http(compose):
    management = "http://127.0.0.1:19991"
    endpoint = "http://127.0.0.1:18080/mcp"

    def wget(*args):
        return compose("exec", "-T", "clickhouse", "wget", "-nv", "-O", "-", "-T", "5", "-t", "1",
                       *args, capture_output=True)

    deadline = monotonic() + 15
    while True:
        health = wget(management + "/health")
        if not health.returncode and health.stdout.strip() == "ok":
            break
        if monotonic() >= deadline:
            raise RuntimeError(f"HTTP health endpoint did not become ready\n{health.stderr}\n{health.stdout}")
        sleep(0.25)

    def post(request, *headers):
        response = wget("--header=Accept: application/json, text/event-stream",
                        "--header=Content-Type: application/json", *headers,
                        "--post-data=" + json.dumps(request), endpoint)
        if response.returncode:
            raise RuntimeError(f"HTTP MCP request failed\n{response.stderr}")
        return json.loads(response.stdout) if response.stdout else None

    initialized = post(rpc(1, "initialize", protocolVersion="2025-11-25", capabilities={},
                           clientInfo={"name": "clickhouse-e2e", "version": "1"}))
    if not initialized or initialized.get("result", {}).get("serverInfo", {}).get("name") != "clickhouse-mcp":
        raise RuntimeError(f"HTTP MCP initialization failed\n{initialized}")
    headers = ("--header=MCP-Protocol-Version: " + initialized["result"]["protocolVersion"],)
    post({"jsonrpc": "2.0", "method": "notifications/initialized"}, *headers)
    query = post(call(2, "run_query", query="SELECT count() AS row_count FROM customer_growth"), *headers)
    if "| 3 |" not in result_text(query):
        raise RuntimeError(f"HTTP MCP query returned an unexpected result\n{query}")
    rejected = wget("--server-response", "--header=Origin: https://invalid.example", endpoint)
    if not rejected.returncode or "403 Forbidden" not in rejected.stderr:
        raise RuntimeError(f"The HTTP listener accepted an invalid origin\n{rejected.stderr}")
    metrics = wget(management + "/metrics")
    if metrics.returncode or "mcp_http_requests_total 4\n" not in metrics.stdout:
        raise RuntimeError(f"HTTP metrics query returned an unexpected result\n{metrics.stdout}\n{metrics.stderr}")
    print("PASS: Streamable HTTP initialization and query, origin validation, health and metrics")
