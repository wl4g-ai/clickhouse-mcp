package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/wl4g-ai/clickhouse-mcp/internal/requestlog"
)

func TestHTTPExchangeVerbosity(t *testing.T) {
	payload := strings.Repeat("a", requestlog.PreviewBytes+100)
	answer := strings.Repeat("z", requestlog.PreviewBytes+200)
	for _, level := range []int{0, 1, 4, 8, 10} {
		t.Run(strconv.Itoa(level), func(t *testing.T) {
			var logs bytes.Buffer
			telemetry := &httpTelemetry{traffic: requestlog.New(&logs, level)}
			handler := telemetry.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != payload {
					t.Errorf("handler received an altered request body: %v", err)
				}
				w.Header().Set("Set-Cookie", "response-secret")
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusCreated)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("flush response: %v", err)
				}
				_, _ = io.WriteString(w, answer[:1000])
				_, _ = io.WriteString(w, answer[1000:])
			}))
			req := httptest.NewRequest(http.MethodPost, "/mcp?key=query-secret", strings.NewReader(payload))
			req.ContentLength = -1
			req.Header.Set("Authorization", "request-secret")
			req.Header.Set("X-Api-Key", "api-secret")
			req.Header.Set("Accept", "application/json")
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if out.Code != http.StatusCreated || out.Body.String() != answer || telemetry.requests.Load() != 1 {
				t.Fatal("telemetry altered the response or request counter")
			}
			if level == 0 {
				if logs.Len() != 0 {
					t.Fatalf("unexpected exchange log: %s", &logs)
				}
				return
			}
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if string(entry["status"]) != "201" || len(entry["duration"]) == 0 {
				t.Fatalf("unexpected access log: %s", &logs)
			}
			for _, direction := range []string{"request", "response"} {
				if _, ok := entry[direction+"_header_names"]; ok != (level == 4) {
					t.Errorf("unexpected %s header names at level %d", direction, level)
				}
				if _, ok := entry[direction+"_headers"]; ok != (level >= 8) {
					t.Errorf("unexpected %s headers at level %d", direction, level)
				}
				raw, ok := entry[direction+"_body"]
				if ok != (level >= 8) {
					t.Fatalf("unexpected %s body at level %d", direction, level)
				}
				if !ok {
					continue
				}
				var body struct {
					Bytes     int    `json:"bytes"`
					Preview   string `json:"preview"`
					Truncated bool   `json:"truncated"`
				}
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Fatal(err)
				}
				want := payload
				if direction == "response" {
					want = answer
				}
				if body.Bytes != len(want) || (level == 10 && (body.Preview != want[:requestlog.PreviewBytes] || !body.Truncated)) ||
					(level < 10 && body.Preview != "") {
					t.Errorf("unexpected %s body details at level %d", direction, level)
				}
			}
			if strings.Contains(logs.String(), "-secret") {
				t.Fatal("exchange log exposed a header or query credential")
			}
		})
	}
}
