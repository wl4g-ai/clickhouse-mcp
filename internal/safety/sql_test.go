package safety

import (
	"strings"
	"testing"
)

func TestEnforceReadOnly_AllowsSelect(t *testing.T) {
	cases := []string{
		"SELECT 1",
		"select 1",
		"Select 1",
		"  SELECT 1",
		"\tSELECT 1\n",
		"SELECT * FROM users",
		"SELECT * FROM users;",
		"SELECT * FROM users; ",
		"SELECT * FROM users;\n",
		"SELECT 'hello;world' FROM t",
		"SELECT \"col;name\" FROM t",
		"SELECT `id;here` FROM t",
		"SELECT 'it''s a test' FROM t",
		"SELECT '\\'quoted\\'' FROM t",
		"SELECT 1 /* mid; query comment */",
		"SELECT 1 -- trailing comment",
		"/* leading block */ SELECT 1",
		"-- leading line\nSELECT 1",
		"EXPLAIN SELECT * FROM users",
		"explain SELECT 1",
		// CTEs:
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"with t AS (SELECT * FROM y) SELECT count() FROM t",
		// Metadata queries:
		"SHOW DATABASES",
		"SHOW TABLES FROM system",
		"DESCRIBE TABLE users",
		"DESC users",
		"describe users",
	}
	for _, q := range cases {
		t.Run(q, func(t *testing.T) {
			if err := EnforceReadOnly(q); err != nil {
				t.Errorf("EnforceReadOnly(%q) = %v, want nil", q, err)
			}
		})
	}
}

func TestEnforceReadOnly_RejectsWrites(t *testing.T) {
	cases := []struct {
		query   string
		wantErr string
	}{
		{"INSERT INTO users VALUES (1)", "only SELECT"},
		{"UPDATE users SET name='x'", "only SELECT"},
		{"DELETE FROM users", "only SELECT"},
		{"DROP TABLE users", "only SELECT"},
		{"TRUNCATE TABLE users", "only SELECT"},
		{"CREATE TABLE x (id INT)", "only SELECT"},
		{"ALTER TABLE x ADD COLUMN y INT", "only SELECT"},
		{"ATTACH TABLE x", "only SELECT"},
		{"DETACH TABLE x", "only SELECT"},
		{"OPTIMIZE TABLE x", "only SELECT"},
		{"RENAME TABLE x TO y", "only SELECT"},
		{"GRANT SELECT ON x TO user", "only SELECT"},
		{"REVOKE SELECT ON x FROM user", "only SELECT"},
		{"SET allow_experimental=1", "only SELECT"},
		{"SYSTEM RELOAD CONFIG", "only SELECT"},
		{"USE other_db", "only SELECT"},
		{"(SELECT 1)", "only SELECT"},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			err := EnforceReadOnly(tc.query)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %q, want to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestEnforceReadOnly_RejectsMultiStatement(t *testing.T) {
	cases := []string{
		"SELECT 1; DROP TABLE users",
		"SELECT 1;DROP TABLE users",
		"SELECT 1; SELECT 2",
		"SELECT 1; -- still injection\nDROP TABLE users",
		"SELECT * FROM users WHERE id=1; INSERT INTO logs VALUES (1)",
	}
	for _, q := range cases {
		t.Run(q, func(t *testing.T) {
			err := EnforceReadOnly(q)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), "multi-statement") {
				t.Errorf("err = %q, want to contain 'multi-statement'", err.Error())
			}
		})
	}
}

func TestEnforceReadOnly_RejectsTableFunctions(t *testing.T) {
	cases := []struct {
		name         string
		query        string
		wantContains string
	}{
		{"url SSRF", "SELECT * FROM url('http://evil.com', 'JSONEachRow')", "URL("},
		{"urlCluster SSRF", "SELECT * FROM urlCluster('default', 'http://x')", "URLCLUSTER("},
		{"file read", "SELECT * FROM file('/etc/passwd', 'TabSeparated')", "FILE("},
		{"input table function", "SELECT * FROM input('x String')", "INPUT("},
		{"mysql remote", "SELECT * FROM mysql('host:3306', 'db', 'tbl', 'u', 'p')", "MYSQL("},
		{"postgres remote", "SELECT * FROM postgresql('host', 'db', 'tbl', 'u', 'p')", "POSTGRESQL("},
		{"mongo remote", "SELECT * FROM mongodb('host:27017', 'db', 'col', 'u', 'p')", "MONGODB("},
		{"s3 read", "SELECT * FROM s3('https://bucket/file', 'KEY', 'SEC')", "S3("},
		{"s3Cluster read", "SELECT * FROM s3Cluster('default', 'https://bucket/f', 'k', 's')", "S3CLUSTER("},
		{"hdfs read", "SELECT * FROM hdfs('hdfs://host/path', 'TSV')", "HDFS("},
		{"azure blob read", "SELECT * FROM azureBlobStorage('cs', 'cn', 'b', 'CSV')", "AZUREBLOBSTORAGE("},
		{"jdbc external", "SELECT * FROM jdbc('jdbc:mysql://host', 'SELECT 1')", "JDBC("},
		{"odbc external", "SELECT * FROM odbc('DSN=x', 'db', 'tbl')", "ODBC("},
		{"remote node", "SELECT * FROM remote('other-host', system.users)", "REMOTE("},
		{"remoteSecure node", "SELECT * FROM remoteSecure('other-host', system.users)", "REMOTESECURE("},
		{"cluster query", "SELECT * FROM cluster('all', system.parts)", "CLUSTER("},
		{"clusterAllReplicas", "SELECT * FROM clusterAllReplicas('all', system.parts)", "CLUSTERALLREPLICAS("},
		{"executable RCE", "SELECT * FROM executable('/bin/sh -c id', 'JSONEachRow', 'r String')", "EXECUTABLE("},
		{"outfile write", "SELECT 1 INTO OUTFILE '/tmp/x'", "OUTFILE"},
		{"dumpfile write", "SELECT 1 INTO DUMPFILE '/tmp/x'", "DUMPFILE"},
		{"cte hides url", "WITH x AS (SELECT * FROM url('http://x')) SELECT * FROM x", "URL("},
		{"uppercase URL", "SELECT * FROM URL('http://evil')", "URL("},
		{"case mixed Url", "SELECT * FROM Url('http://evil')", "URL("},
		{"outfile via leading explain", "EXPLAIN SELECT 1 INTO OUTFILE '/tmp/x'", "OUTFILE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := EnforceReadOnly(tc.query)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantContains) {
				t.Errorf("err = %q, want to contain %q", err.Error(), tc.wantContains)
			}
		})
	}
}

func TestEnforceReadOnly_BlockedTokensInsideStringsAreAllowed(t *testing.T) {
	cases := []string{
		`SELECT 'url(http://x)' FROM t`,
		`SELECT "file(x)" FROM t`,
		"SELECT `outfile` FROM t",
		`SELECT 1 -- url('hidden')`,
		`SELECT 1 /* outfile in comment */`,
		`SELECT * FROM t WHERE col = 'INTO OUTFILE'`,
		`SELECT * FROM t WHERE name = 's3://bucket/x'`,
	}
	for _, q := range cases {
		t.Run(q, func(t *testing.T) {
			if err := EnforceReadOnly(q); err != nil {
				t.Errorf("EnforceReadOnly(%q) = %v, want nil", q, err)
			}
		})
	}
}

func TestEnforceReadOnly_SimilarNamesDoNotFalsePositive(t *testing.T) {
	// Real-world function/column names that contain blocked-token prefixes
	// but should NOT trigger rejection.
	cases := []string{
		"SELECT urlencode('http://x')",
		"SELECT URLDecode('http://x') FROM t",
		"SELECT my_url(x) FROM t",
		"SELECT my_file_path FROM t",
		"SELECT file_size FROM stats",
		"SELECT clusters FROM info",
		"SELECT outfile_path FROM t",
	}
	for _, q := range cases {
		t.Run(q, func(t *testing.T) {
			if err := EnforceReadOnly(q); err != nil {
				t.Errorf("EnforceReadOnly(%q) = %v, want nil", q, err)
			}
		})
	}
}

func TestEnforceReadOnly_EdgeCases(t *testing.T) {
	cases := []struct {
		name    string
		query   string
		wantErr string
	}{
		{"empty", "", "empty query"},
		{"whitespace only", "   \t\n", "empty query"},
		{"line comment only", "-- just a comment", "empty query"},
		{"block comment only", "/* just a comment */", "empty query"},
		{"unterminated block comment", "/* never closes", "unterminated"},
		{"unterminated nested looking comment", "/* /* ", "unterminated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := EnforceReadOnly(tc.query)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %q, want to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestEnforceReadOnly_AttackPatterns(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"comment-wrapped DROP after leading comment", "/* harmless */ DROP TABLE y"},
		{"select then drop", "SELECT 1; DROP DATABASE prod"},
		{"select then insert", "SELECT * FROM users WHERE id=1; INSERT INTO logs VALUES(1)"},
		{"trailing comment hiding DROP", "SELECT 1; /* hidden */ DROP TABLE x"},
		{"line comment trying to hide", "SELECT 1; -- hidden\nDROP TABLE x"},
		{"select followed by system command", "SELECT 1; SYSTEM RELOAD CONFIG"},
		{"url SSRF inside cte", "WITH bad AS (SELECT * FROM url('http://attacker')) SELECT 1"},
		{"file read disguised as cte", "WITH x AS (SELECT * FROM file('/etc/passwd', 'CSV', 'l String')) SELECT * FROM x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := EnforceReadOnly(tc.query); err == nil {
				t.Errorf("EnforceReadOnly(%q) returned nil, want rejection", tc.query)
			}
		})
	}
}

func TestEnforceReadOnly_SemicolonInsideStringIsAllowed(t *testing.T) {
	cases := []string{
		`SELECT 'a;b;c' FROM t`,
		`SELECT "col;name" FROM t`,
		"SELECT `weird;ident` FROM t",
		`SELECT 1 /* a;b;c */`,
		`SELECT 1 -- comment;with;semis`,
		`SELECT 'a''b;c' FROM t`,
	}
	for _, q := range cases {
		t.Run(q, func(t *testing.T) {
			if err := EnforceReadOnly(q); err != nil {
				t.Errorf("EnforceReadOnly(%q) = %v, want nil", q, err)
			}
		})
	}
}
