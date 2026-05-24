// Package safety enforces read-only SQL access for tools that accept
// arbitrary input from an LLM.
//
// This is gateway-level defense, not the real security boundary.
// The boundary is the ClickHouse connection itself, which runs with
// readonly=2 (see internal/clickhouse). This package catches obvious
// abuse early with readable errors and avoids the DB round-trip.
package safety

import (
	"fmt"
	"strings"
)

// Leading keywords the validator accepts. WITH covers CTEs;
// SHOW/DESCRIBE cover metadata reads.
var allowedLeadingKeywords = []string{
	"SELECT", "EXPLAIN", "WITH", "SHOW", "DESCRIBE", "DESC",
}

// Tokens that reach outside the database: SSRF via remote table
// functions, arbitrary file read, OUTFILE writes, cross-cluster
// fan-out, executable. ClickHouse readonly=2 already blocks writes,
// but table functions like url()/file()/s3() are technically reads
// and not always covered, so we reject them here too.
var blockedTokens = []string{
	"OUTFILE",
	"DUMPFILE",
	"URL(",
	"URLCLUSTER(",
	"FILE(",
	"INPUT(",
	"MYSQL(",
	"POSTGRESQL(",
	"MONGODB(",
	"HDFS(",
	"S3(",
	"S3CLUSTER(",
	"AZUREBLOBSTORAGE(",
	"JDBC(",
	"ODBC(",
	"REMOTE(",
	"REMOTESECURE(",
	"CLUSTER(",
	"CLUSTERALLREPLICAS(",
	"EXECUTABLE(",
}

// EnforceReadOnly rejects queries that are not read-only, contain
// multiple statements, or reach outside the database.
func EnforceReadOnly(query string) error {
	stripped, err := stripLeadingCommentsWS(query)
	if err != nil {
		return err
	}
	if stripped == "" {
		return fmt.Errorf("empty query")
	}

	keyword := firstKeyword(stripped)
	if !isAllowedKeyword(keyword) {
		return fmt.Errorf("only SELECT, EXPLAIN, WITH, SHOW, or DESCRIBE allowed (got %q)", keyword)
	}

	if hasUnquotedSemicolon(stripped) {
		return fmt.Errorf("multi-statement queries not allowed")
	}

	if blocked := findBlockedToken(stripped); blocked != "" {
		return fmt.Errorf("disallowed construct: %s", blocked)
	}

	return nil
}

func isAllowedKeyword(kw string) bool {
	upper := strings.ToUpper(kw)
	for _, allowed := range allowedLeadingKeywords {
		if upper == allowed {
			return true
		}
	}
	return false
}

func firstKeyword(s string) string {
	end := 0
	for end < len(s) {
		if !isLetter(s[end]) {
			break
		}
		end++
	}
	return s[:end]
}

func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isWordChar(c byte) bool {
	return isLetter(c) || (c >= '0' && c <= '9') || c == '_'
}

func stripLeadingCommentsWS(s string) (string, error) {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "--") {
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				return "", nil
			}
			s = s[i+1:]
			continue
		}
		if strings.HasPrefix(s, "/*") {
			end := strings.Index(s, "*/")
			if end < 0 {
				return "", fmt.Errorf("unterminated block comment")
			}
			s = s[end+2:]
			continue
		}
		break
	}
	return s, nil
}

func hasUnquotedSemicolon(s string) bool {
	var (
		inSingle, inDouble, inBacktick bool
		inLine, inBlock                bool
	)
	n := len(s)
	for i := 0; i < n; i++ {
		c := s[i]
		switch {
		case inLine:
			if c == '\n' {
				inLine = false
			}
		case inBlock:
			if c == '*' && i+1 < n && s[i+1] == '/' {
				inBlock = false
				i++
			}
		case inSingle:
			if c == '\\' && i+1 < n {
				i++
				continue
			}
			if c == '\'' {
				if i+1 < n && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			}
		case inBacktick:
			if c == '`' {
				inBacktick = false
			}
		default:
			switch c {
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case '`':
				inBacktick = true
			case '-':
				if i+1 < n && s[i+1] == '-' {
					inLine = true
					i++
				}
			case '/':
				if i+1 < n && s[i+1] == '*' {
					inBlock = true
					i++
				}
			case ';':
				if strings.TrimSpace(s[i+1:]) != "" {
					return true
				}
			}
		}
	}
	return false
}

// findBlockedToken scans the query outside of string literals and
// comments and returns the first matching blocked token, or "".
func findBlockedToken(s string) string {
	upper := strings.ToUpper(s)
	n := len(upper)
	var (
		inSingle, inDouble, inBacktick bool
		inLine, inBlock                bool
	)
	for i := 0; i < n; i++ {
		c := upper[i]
		switch {
		case inLine:
			if c == '\n' {
				inLine = false
			}
		case inBlock:
			if c == '*' && i+1 < n && upper[i+1] == '/' {
				inBlock = false
				i++
			}
		case inSingle:
			if c == '\\' && i+1 < n {
				i++
				continue
			}
			if c == '\'' {
				if i+1 < n && upper[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			}
		case inBacktick:
			if c == '`' {
				inBacktick = false
			}
		default:
			switch c {
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case '`':
				inBacktick = true
			case '-':
				if i+1 < n && upper[i+1] == '-' {
					inLine = true
					i++
				}
			case '/':
				if i+1 < n && upper[i+1] == '*' {
					inBlock = true
					i++
				}
			default:
				// Only check at word boundaries on the left.
				if i > 0 && isWordChar(upper[i-1]) {
					continue
				}
				for _, tok := range blockedTokens {
					if matchesAt(upper, i, tok) {
						return tok
					}
				}
			}
		}
	}
	return ""
}

// matchesAt returns true if tok appears at position i, requiring a
// trailing word boundary when tok ends with a word char (so OUTFILE
// matches "OUTFILE '/tmp/x'" but not "OUTFILE_PATH").
func matchesAt(s string, i int, tok string) bool {
	if i+len(tok) > len(s) {
		return false
	}
	if s[i:i+len(tok)] != tok {
		return false
	}
	last := tok[len(tok)-1]
	if isWordChar(last) {
		end := i + len(tok)
		if end < len(s) && isWordChar(s[end]) {
			return false
		}
	}
	return true
}
