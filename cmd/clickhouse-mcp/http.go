package main

import (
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
	"github.com/wl4g-ai/clickhouse-mcp/internal/requestlog"
	"github.com/wl4g-ai/clickhouse-mcp/internal/tools"
)

func serveHTTP(ctx context.Context, cfg *config, registry *tools.Registry, logger *slog.Logger, traffic *requestlog.Logger, port, metricsPort int) error {
	telemetry := &httpTelemetry{traffic: traffic}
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
	traffic  *requestlog.Logger
	requests atomic.Uint64
}

func (t *httpTelemetry) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.requests.Add(1)
		serve := next.ServeHTTP
		if validOrigin(r) {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		} else {
			serve = func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
			}
		}
		if !t.traffic.Enabled(1) {
			serve(w, r)
			return
		}
		start := time.Now()
		response := &loggedResponse{ResponseWriter: w}
		request := bodyCapture{preview: t.traffic.Enabled(10)}
		if t.traffic.Enabled(8) {
			response.body = &bodyCapture{preview: request.preview}
			if r.Body != nil {
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.TeeReader(r.Body, &request), r.Body}
			}
		}
		serve(response, r)
		t.logExchange(r, response, request, time.Since(start))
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

type bodyCapture struct {
	size    int64
	prefix  []byte
	preview bool
}

func (b *bodyCapture) Write(data []byte) (int, error) {
	b.size += int64(len(data))
	if b.preview {
		b.prefix = append(b.prefix, data[:min(len(data), requestlog.PreviewBytes-len(b.prefix))]...)
	}
	return len(data), nil
}

type loggedResponse struct {
	http.ResponseWriter
	status int
	body   *bodyCapture
}

func (w *loggedResponse) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *loggedResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(data)
	if w.body != nil {
		_, _ = w.body.Write(data[:n])
	}
	return n, err
}

func (w *loggedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *loggedResponse) FlushError() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *loggedResponse) Flush() { _ = w.FlushError() }

func (t *httpTelemetry) logExchange(r *http.Request, response *loggedResponse, request bodyCapture, elapsed time.Duration) {
	status := response.status
	if status == 0 {
		status = http.StatusOK
	}
	attrs := []slog.Attr{slog.String("method", r.Method), slog.String("path", r.URL.Path),
		slog.Int("status", status), slog.Duration("duration", elapsed)}
	if t.traffic.Enabled(4) {
		values := t.traffic.Enabled(8)
		attrs = append(attrs, logHTTPHeaders("request", r.Header, values), logHTTPHeaders("response", response.Header(), values))
	}
	if response.body != nil {
		size := request.size
		if r.ContentLength >= 0 {
			size = r.ContentLength
		}
		attrs = append(attrs, t.traffic.Body("request_body", size, string(request.prefix)),
			t.traffic.Body("response_body", response.body.size, string(response.body.prefix)))
	}
	t.traffic.Exchange(r.Context(), "http", attrs...)
}

func logHTTPHeaders(direction string, headers http.Header, includeValues bool) slog.Attr {
	if !includeValues {
		names := make([]string, 0, len(headers))
		for name := range headers {
			names = append(names, name)
		}
		slices.Sort(names)
		return slog.Any(direction+"_header_names", names)
	}
	values := make(http.Header, len(headers))
	for name, value := range headers {
		if sensitiveHeader(name) {
			value = []string{"[redacted]"}
		}
		values[name] = value
	}
	return slog.Any(direction+"_headers", values)
}

func sensitiveHeader(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "referer", "location", "x-clickhouse-key", "x-clickhouse-user":
		return true
	}
	for _, part := range []string{"authorization", "cookie", "token", "api-key", "apikey", "password", "secret", "session-id", "credential"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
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
