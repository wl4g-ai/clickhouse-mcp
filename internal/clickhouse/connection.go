package clickhouse

import (
	"cmp"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

type Config struct {
	Addr         string
	Username     string
	Password     string
	Database     string
	TLS          TLSConfig
	QueryTimeout time.Duration
	MaxRows      int
}

func (c Config) Validate() error {
	_, err := c.connectionOptions()
	return err
}

func (c Config) connectionOptions() (*clickhouse.Options, error) {
	if c.Addr == "" {
		return nil, errors.New("addr is required")
	}

	opts := &clickhouse.Options{
		Addr: []string{c.Addr},
		Auth: clickhouse.Auth{
			Username: cmp.Or(c.Username, "default"),
			Password: c.Password,
			Database: c.Database,
		},
	}

	addr, jdbc := strings.CutPrefix(c.Addr, "jdbc:clickhouse:")
	if !jdbc {
		addr, jdbc = strings.CutPrefix(addr, "jdbc:ch:")
	}
	if jdbc && strings.HasPrefix(addr, "//") {
		addr = "http:" + addr
	}
	if !jdbc && !strings.HasPrefix(addr, "jdbc:") && !strings.Contains(addr, "://") {
		if err := c.TLS.applyTo(nil); err != nil {
			return nil, err
		}
		return opts, nil
	}

	endpoint, err := url.Parse(addr)
	if err != nil {
		return nil, errors.New("invalid ClickHouse URL")
	}
	if endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		return nil, errors.New("ClickHouse URL must use http or https")
	}
	if endpoint.Hostname() == "" || strings.Contains(endpoint.Host, ",") {
		return nil, errors.New("ClickHouse URL must specify one host")
	}
	params, err := url.ParseQuery(endpoint.RawQuery)
	if err != nil {
		return nil, errors.New("invalid ClickHouse URL query parameters")
	}

	secure := endpoint.Scheme == "https" || strings.EqualFold(params.Get("ssl"), "true")
	opts.Addr[0] = endpoint.Host
	if jdbc && endpoint.Port() == "" {
		port := "8123"
		if secure {
			port = "8443"
		}
		opts.Addr[0] = net.JoinHostPort(endpoint.Hostname(), port)
	}
	urlPassword, _ := endpoint.User.Password()
	opts.Protocol = clickhouse.HTTP
	opts.Auth.Username = cmp.Or(c.Username, params.Get("user"), params.Get("username"), endpoint.User.Username(), opts.Auth.Username)
	opts.Auth.Password = cmp.Or(c.Password, params.Get("password"), urlPassword)
	opts.Auth.Database = cmp.Or(c.Database, strings.TrimPrefix(endpoint.Path, "/"), params.Get("database"))
	if secure {
		opts.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if err := c.TLS.applyTo(opts.TLS); err != nil {
		return nil, err
	}
	if secure && opts.Auth.Password == "" && len(opts.TLS.Certificates) == 0 {
		// clickhouse-go otherwise selects client certificate authentication for an empty password.
		opts.HttpHeaders = map[string]string{"X-ClickHouse-SSL-Certificate-Auth": "off"}
	}
	return opts, nil
}
