package clickhouse

import (
	"context"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestConnectionOptions(t *testing.T) {
	cases := []struct {
		name     string
		cfg      Config
		addr     string
		protocol clickhouse.Protocol
		secure   bool
		auth     clickhouse.Auth
	}{
		{
			name: "native",
			cfg:  Config{Addr: "localhost:9000"},
			addr: "localhost:9000",
			auth: clickhouse.Auth{Username: "default"},
		},
		{
			name:     "jdbc https defaults",
			cfg:      Config{Addr: "jdbc:clickhouse:https://example.com"},
			addr:     "example.com:8443",
			protocol: clickhouse.HTTP,
			secure:   true,
			auth:     clickhouse.Auth{Username: "default"},
		},
		{
			name:     "jdbc ssl flag enables tls",
			cfg:      Config{Addr: "jdbc:clickhouse:http://example.com?ssl=true"},
			addr:     "example.com:8443",
			protocol: clickhouse.HTTP,
			secure:   true,
			auth:     clickhouse.Auth{Username: "default"},
		},
		{
			name:     "jdbc https explicit port and credentials",
			cfg:      Config{Addr: "jdbc:clickhouse:https://example.com:443/analytics?user=reader&password=a%2Bb&ssl=false"},
			addr:     "example.com:443",
			protocol: clickhouse.HTTP,
			secure:   true,
			auth:     clickhouse.Auth{Username: "reader", Password: "a+b", Database: "analytics"},
		},
		{
			name: "explicit settings override URL values",
			cfg: Config{
				Addr:     "jdbc:clickhouse:https://url-user:url-password@[::1]/url-db",
				Username: "reader",
				Password: "configured-password",
				Database: "metrics",
			},
			addr:     "[::1]:8443",
			protocol: clickhouse.HTTP,
			secure:   true,
			auth:     clickhouse.Auth{Username: "reader", Password: "configured-password", Database: "metrics"},
		},
		{
			name:     "jdbc short form defaults to http",
			cfg:      Config{Addr: "jdbc:ch://example.com?database=metrics"},
			addr:     "example.com:8123",
			protocol: clickhouse.HTTP,
			auth:     clickhouse.Auth{Username: "default", Database: "metrics"},
		},
		{
			name:     "plain http",
			cfg:      Config{Addr: "http://localhost:8123/default"},
			addr:     "localhost:8123",
			protocol: clickhouse.HTTP,
			auth:     clickhouse.Auth{Username: "default", Database: "default"},
		},
		{
			name:     "plain https uses standard https port",
			cfg:      Config{Addr: "https://reader:secret@example.com"},
			addr:     "example.com",
			protocol: clickhouse.HTTP,
			secure:   true,
			auth:     clickhouse.Auth{Username: "reader", Password: "secret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := tc.cfg.connectionOptions()
			if err != nil {
				t.Fatal(err)
			}
			if len(opts.Addr) != 1 || opts.Addr[0] != tc.addr {
				t.Errorf("address = %v, want %q", opts.Addr, tc.addr)
			}
			if opts.Protocol != tc.protocol || (opts.TLS != nil) != tc.secure {
				t.Errorf("protocol = %s, TLS = %t, want %s, TLS = %t", opts.Protocol, opts.TLS != nil, tc.protocol, tc.secure)
			}
			if opts.TLS != nil && opts.TLS.InsecureSkipVerify {
				t.Error("TLS certificate verification is disabled")
			}
			if opts.Auth != tc.auth {
				t.Error("unexpected connection credentials or database")
			}
		})
	}
}

func TestOpenRejectsMalformedURLWithoutCredentials(t *testing.T) {
	cases := []struct {
		addr    string
		wantErr string
	}{
		{"jdbc:clickhouse:https://reader:secret@host:bad", "invalid ClickHouse URL"},
		{"jdbc:clickhouse:https://host?password=secret%zz", "invalid ClickHouse URL query parameters"},
		{"jdbc:clickhouse:https:///metrics?password=secret", "must specify one host"},
		{"jdbc:clickhouse:tcp://host?password=secret", "must use http or https"},
	}
	for _, tc := range cases {
		_, err := Open(context.Background(), Config{Addr: tc.addr})
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "secret") {
			t.Errorf("error = %v, want %q without credentials", err, tc.wantErr)
		}
	}
}

func TestOptionalTLSFilesRequireHTTPS(t *testing.T) {
	for _, addr := range []string{"localhost:9000", "http://localhost:8123"} {
		cfg := Config{Addr: addr, TLS: TLSConfig{CAFile: "fixture.pem"}}
		if _, err := cfg.connectionOptions(); err == nil || !strings.Contains(err.Error(), "require an HTTPS connection") {
			t.Errorf("addr %s: expected TLS configuration rejection, got %v", addr, err)
		}
	}
}

func TestTLSClientCertificateRequiresKey(t *testing.T) {
	cfg := Config{Addr: "https://localhost", TLS: TLSConfig{ClientCertFile: "fixture.crt"}}
	if _, err := cfg.connectionOptions(); err == nil || !strings.Contains(err.Error(), "certificate and key files") {
		t.Fatalf("expected incomplete certificate pair to fail, got %v", err)
	}
}
