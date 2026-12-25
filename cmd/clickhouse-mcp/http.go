package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/wl4g-ai/clickhouse-mcp/internal/tools"
)

func serveHTTP(ctx context.Context, cfg *config, registry *tools.Registry, logger *slog.Logger, port, metricsPort, verbose int) error {
	telemetry := &httpTelemetry{logger: logger, verbose: verbose}
	mux := http.NewServeMux()
	mux.Handle("/mcp", telemetry.wrap(streamableHandler(registry, logger)))
	api := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}

	var listeners net.ListenConfig
	apiListener, err := listeners.Listen(ctx, "tcp", net.JoinHostPort(cfg.HTTPHost, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("listen for MCP HTTP: %w", err)
	}
	defer apiListener.Close()

	var management *http.Server
	var mgmtListener net.Listener
	if cfg.Mgmt.Enabled {
		if metricsPort == 0 {
			metricsPort = cfg.Mgmt.Port
		}
		mgmtListener, err = listeners.Listen(ctx, "tcp", net.JoinHostPort(cfg.Mgmt.Host, strconv.Itoa(metricsPort)))
		if err != nil {
			return fmt.Errorf("listen for management HTTP: %w", err)
		}
		defer mgmtListener.Close()
		management = &http.Server{Handler: telemetry.managementHandler(), ReadHeaderTimeout: 5 * time.Second}
	}

	failures := make(chan error, 2)
	go func() { failures <- api.Serve(apiListener) }()
	logger.Info("MCP HTTP listening", "addr", apiListener.Addr().String(), "path", "/mcp")
	if management != nil {
		go func() { failures <- management.Serve(mgmtListener) }()
		logger.Info("management HTTP listening", "addr", mgmtListener.Addr().String())
	}

	select {
	case <-ctx.Done():
	case err = <-failures:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := api.Shutdown(shutdown); err != nil {
		_ = api.Close()
	}
	if management != nil {
		if err := management.Shutdown(shutdown); err != nil {
			_ = management.Close()
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func streamableHandler(registry *tools.Registry, logger *slog.Logger) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: version}, &mcp.ServerOptions{Logger: logger})
	for _, def := range registry.Definitions() {
		tool, _ := registry.Get(def.Name)
		server.AddTool(&mcp.Tool{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema},
			func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				args := request.Params.Arguments
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				result, err := tool.Call(ctx, args)
				if err != nil {
					logger.Warn("tool failed", "tool", tool.Name(), "err", err)
					result = tools.ErrorResult(err.Error())
				}
				content := make([]mcp.Content, 0, len(result.Content))
				for _, item := range result.Content {
					content = append(content, &mcp.TextContent{Text: item.Text})
				}
				return &mcp.CallToolResult{Content: content, IsError: result.IsError}, nil
			})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: logger})
}

type httpTelemetry struct {
	logger   *slog.Logger
	verbose  int
	requests atomic.Uint64
}

func (t *httpTelemetry) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.requests.Add(1)
		start := time.Now()
		response := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		if validOrigin(r) {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
			var preview []byte
			if t.verbose >= 10 {
				// Keep the original body available to the MCP handler.
				preview, _ = io.ReadAll(io.LimitReader(r.Body, 2048))
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(preview), r.Body), r.Body}
			}
			next.ServeHTTP(response, r)
			t.logRequest(r, response.status, time.Since(start), preview)
			return
		}
		http.Error(response, "forbidden origin", http.StatusForbidden)
		t.logRequest(r, response.status, time.Since(start), nil)
	})
}

func validOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	origin, err := url.Parse(origins[0])
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme && strings.EqualFold(origin.Host, r.Host) &&
		origin.User == nil && origin.Path == "" && origin.RawQuery == "" && !origin.ForceQuery && origin.Fragment == ""
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (t *httpTelemetry) logRequest(r *http.Request, status int, elapsed time.Duration, preview []byte) {
	if t.verbose == 0 {
		return
	}
	attrs := []slog.Attr{slog.String("method", r.Method), slog.String("path", r.URL.Path),
		slog.Int("status", status), slog.Duration("duration", elapsed)}
	if t.verbose >= 4 {
		names := make([]string, 0, len(r.Header))
		for name := range r.Header {
			names = append(names, name)
		}
		slices.Sort(names)
		attrs = append(attrs, slog.Any("header_names", names))
	}
	if t.verbose >= 8 {
		attrs = append(attrs, slog.Int64("body_length", r.ContentLength))
		for _, header := range []string{"Accept", "Content-Type", "Mcp-Protocol-Version"} {
			if value := r.Header.Get(header); value != "" {
				attrs = append(attrs, slog.String(header, value))
			}
		}
	}
	if len(preview) > 0 {
		attrs = append(attrs, slog.String("body_preview", string(preview)))
	}
	t.logger.LogAttrs(r.Context(), slog.LevelInfo, "MCP HTTP request", attrs...)
}

func (t *httpTelemetry) managementHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = fmt.Fprintf(w, "# TYPE mcp_http_requests_total counter\nmcp_http_requests_total %d\n", t.requests.Load())
	})
	return mux
}
