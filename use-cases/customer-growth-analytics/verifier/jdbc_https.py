"""Verify the JDBC HTTPS use case through the binary's MCP stdio interface."""

import json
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

    def run_mcp(cert_file):
        return compose(
            "exec", "-T", "-e", f"CLICKHOUSE_URL={address}", "-e", "CLICKHOUSE_USERNAME=",
            "-e", "CLICKHOUSE_PASSWORD=", "-e", "CLICKHOUSE_DATABASE=", "-e", "MCP_MODE=readonly",
            "-e", f"SSL_CERT_FILE={cert_file}", "clickhouse", "/opt/e2e/mcp-clickhouse",
            input=payload, capture_output=True,
        )

    process = run_mcp("/opt/e2e/ca.crt")
    if process.returncode:
        raise RuntimeError(process.stderr.strip())
    if password in process.stderr or params.partition("password=")[2] in process.stderr:
        raise RuntimeError("The MCP logs contain test credentials")

    try:
        responses = [json.loads(line) for line in process.stdout.splitlines()]
        if [response["id"] for response in responses] != list(range(1, 9)):
            raise ValueError("unexpected MCP response IDs")
        if responses[0]["result"]["serverInfo"]["name"] != "mcp-clickhouse":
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

    untrusted = run_mcp("/dev/null")
    if untrusted.returncode != 1 or "certificate signed by unknown authority" not in untrusted.stderr:
        raise RuntimeError(f"The connection should reject the untrusted certificate\n{untrusted.stderr}")

    print("PASS: JDBC HTTPS authentication, schema and analytics queries, read-only guard, and certificate verification")
