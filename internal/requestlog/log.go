// Package requestlog writes opt-in request and response diagnostics.
package requestlog

import (
	"context"
	"io"
	"log/slog"
)

const PreviewBytes = 2048

type Logger struct {
	logger *slog.Logger
	level  int
}

func New(out io.Writer, level int) *Logger {
	if level == 0 {
		return nil
	}
	return &Logger{logger: slog.New(slog.NewJSONHandler(out, nil)), level: level}
}

func (l *Logger) Enabled(level int) bool {
	return l != nil && l.level >= level
}

func (l *Logger) Exchange(ctx context.Context, transport string, attrs ...slog.Attr) {
	if l.Enabled(1) {
		l.logger.LogAttrs(ctx, slog.LevelInfo, "MCP exchange", append(attrs, slog.String("transport", transport))...)
	}
}

func (l *Logger) Bytes(name string, data []byte) slog.Attr {
	preview := ""
	if l.Enabled(10) {
		preview = string(data[:min(len(data), PreviewBytes)])
	}
	return l.Body(name, int64(len(data)), preview)
}

// Body reports the payload size and, at level 10, a bounded preview.
// Preview may already be a prefix of the payload when it came from a stream.
func (l *Logger) Body(name string, size int64, preview string) slog.Attr {
	if !l.Enabled(8) {
		return slog.Attr{}
	}
	attrs := []slog.Attr{slog.Int64("bytes", size)}
	if l.Enabled(10) && preview != "" {
		preview = preview[:min(len(preview), PreviewBytes)]
		attrs = append(attrs, slog.String("preview", preview), slog.Bool("truncated", size > int64(len(preview))))
	}
	return slog.Attr{Key: name, Value: slog.GroupValue(attrs...)}
}
