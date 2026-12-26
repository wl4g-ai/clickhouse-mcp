package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/wl4g-ai/clickhouse-mcp/internal/requestlog"
)

type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

type Server struct {
	logger   *slog.Logger
	traffic  *requestlog.Logger
	handlers map[string]HandlerFunc

	mu  sync.Mutex
	out *bufio.Writer
}

func NewServer(logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Server{
		logger:   logger,
		handlers: make(map[string]HandlerFunc),
	}
}

func (s *Server) Handle(method string, fn HandlerFunc) {
	s.handlers[method] = fn
}

// SetTrafficLogger enables diagnostics before serving a stream.
func (s *Server) SetTrafficLogger(logger *requestlog.Logger) {
	s.traffic = logger
}

func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = bufio.NewWriter(out)

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 1<<16), 16<<20)

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.dispatch(ctx, scanner.Bytes())
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("scan: %w", err)
	}
	return nil
}

func (s *Server) dispatch(ctx context.Context, line []byte) {
	start := time.Now()
	var req Request
	response := s.handleRequest(ctx, line, &req)
	var reply []byte
	if response != nil {
		reply = s.write(response)
	}
	if s.traffic.Enabled(1) {
		attrs := []slog.Attr{slog.String("method", req.Method), slog.Duration("duration", time.Since(start)),
			slog.Bool("has_response", response != nil)}
		if response != nil && response.Error != nil {
			attrs = append(attrs, slog.Int("rpc_error_code", response.Error.Code))
		}
		if s.traffic.Enabled(4) && len(req.ID) > 0 {
			attrs = append(attrs, slog.Any("request_id", req.ID))
		}
		s.traffic.Exchange(ctx, "stdio", append(attrs, s.traffic.Bytes("request_body", line), s.traffic.Bytes("response_body", reply))...)
	}
}

func (s *Server) handleRequest(ctx context.Context, line []byte, req *Request) *Response {
	if err := json.Unmarshal(line, req); err != nil {
		return errorResponse(nil, CodeParseError, "parse error", err.Error())
	}
	if err := req.Validate(); err != nil {
		if !req.IsNotification() {
			return errorResponse(req.ID, CodeInvalidRequest, "invalid request", err.Error())
		}
		return nil
	}

	fn, ok := s.handlers[req.Method]
	if !ok {
		if !req.IsNotification() {
			return errorResponse(req.ID, CodeMethodNotFound, "method not found", req.Method)
		}
		return nil
	}

	result, err := fn(ctx, req.Params)
	if req.IsNotification() {
		if err != nil {
			s.logger.Warn("notification handler failed",
				"method", req.Method, "err", err)
		}
		return nil
	}

	if err != nil {
		var rpcErr *Error
		if errors.As(err, &rpcErr) {
			return &Response{JSONRPC: JSONRPCVersion, ID: req.ID, Error: rpcErr}
		}
		return errorResponse(req.ID, CodeInternalError, "internal error", err.Error())
	}

	raw, err := json.Marshal(result)
	if err != nil {
		return errorResponse(req.ID, CodeInternalError, "marshal error", err.Error())
	}
	return &Response{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw}
}

func errorResponse(id json.RawMessage, code int, message, data string) *Response {
	e := &Error{Code: code, Message: message}
	if data != "" {
		raw, err := json.Marshal(data)
		if err == nil {
			e.Data = raw
		}
	}
	return &Response{JSONRPC: JSONRPCVersion, ID: id, Error: e}
}

func (s *Server) write(resp *Response) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.Marshal(resp)
	if err != nil {
		s.logger.Error("write response", "err", err)
		return nil
	}
	if _, err := s.out.Write(append(data, '\n')); err != nil {
		s.logger.Error("write response", "err", err)
		return nil
	}
	if err := s.out.Flush(); err != nil {
		s.logger.Error("flush response", "err", err)
		return nil
	}
	return data
}
