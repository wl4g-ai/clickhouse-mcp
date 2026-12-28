package clickhouse

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

type TLSConfig struct {
	CAFile         string
	ClientCertFile string
	ClientKeyFile  string
}

func (c TLSConfig) applyTo(config *tls.Config) error {
	if c == (TLSConfig{}) {
		return nil
	}
	if config == nil {
		return errors.New("ClickHouse TLS files require an HTTPS connection")
	}
	if (c.ClientCertFile == "") != (c.ClientKeyFile == "") {
		return errors.New("both ClickHouse TLS client certificate and key files are required")
	}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return fmt.Errorf("read ClickHouse TLS CA file: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("load system CA certificates: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return errors.New("ClickHouse TLS CA file contains no PEM certificates")
		}
		config.RootCAs = roots
	}
	if c.ClientCertFile != "" {
		pair, err := tls.LoadX509KeyPair(c.ClientCertFile, c.ClientKeyFile)
		if err != nil {
			return fmt.Errorf("load ClickHouse TLS client certificate: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return nil
}
