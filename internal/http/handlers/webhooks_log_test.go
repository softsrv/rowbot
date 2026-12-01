package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// rowingServicerFunc adapts a function to rowingServicer, for tests that
// need ProcessResult to fail or panic.
type rowingServicerFunc func(ctx context.Context, concept2UserID, resultID int64) error

func (f rowingServicerFunc) ProcessResult(ctx context.Context, concept2UserID, resultID int64) error {
	return f(ctx, concept2UserID, resultID)
}

// syncBuffer is a bytes.Buffer safe for concurrent writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs swaps the default slog logger for a JSON one at Info level —
// the level production runs at — and returns a func yielding every record
// logged so far. Tests using it must not call t.Parallel: the default logger
// is process-global.
func captureLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	return func() []map[string]any {
		var records []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("unmarshal log line %q: %v", line, err)
			}
			records = append(records, rec)
		}
		return records
	}
}

// findLog returns the first record with the given message, failing the test
// if there is none.
func findLog(t *testing.T, records []map[string]any, msg string) map[string]any {
	t.Helper()
	for _, rec := range records {
		if rec["msg"] == msg {
			return rec
		}
	}
	t.Fatalf("no %q log record; got %v", msg, records)
	return nil
}

func TestWebhookConcept2_ReceivedLogIncludesResultType(t *testing.T) {
	logs := captureLogs(t)
	h := NewWebhookHandler(newFakeRowingServicer())

	rec := postWebhook(h, `{"type":"result-added","result":{"id":3,"user_id":1,"type":"strength"}}`, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	got := findLog(t, logs(), "concept2 webhook received")
	if got["event_type"] != "result-added" {
		t.Errorf("event_type = %v, want result-added", got["event_type"])
	}
	if got["result_type"] != "strength" {
		t.Errorf("result_type = %v, want strength", got["result_type"])
	}
}

func TestWebhookConcept2_IgnoredLogIncludesResultType(t *testing.T) {
	logs := captureLogs(t)
	h := NewWebhookHandler(newFakeRowingServicer())

	postWebhook(h, `{"type":"result-updated","result":{"id":3,"user_id":1,"type":"skierg"}}`, "application/json")
	postWebhook(h, `{"type":"result-deleted","result_id":745}`, "application/json")

	var ignored []map[string]any
	for _, rec := range logs() {
		if rec["msg"] == "concept2 webhook: ignoring event type" {
			ignored = append(ignored, rec)
		}
	}
	if len(ignored) != 2 {
		t.Fatalf("got %d ignoring-event logs, want 2: %v", len(ignored), ignored)
	}
	if ignored[0]["result_type"] != "skierg" || ignored[0]["result_id"] != float64(3) {
		t.Errorf("result-updated log = %v, want result_type skierg, result_id 3", ignored[0])
	}
	// result-deleted carries no nested result object, so no type to report.
	if ignored[1]["result_type"] != "" || ignored[1]["result_id"] != float64(745) {
		t.Errorf("result-deleted log = %v, want empty result_type, result_id 745", ignored[1])
	}
}

func TestWebhookConcept2_ProcessErrorIsLogged(t *testing.T) {
	logs := captureLogs(t)
	h := NewWebhookHandler(rowingServicerFunc(func(context.Context, int64, int64) error {
		return errors.New("concept2 result: fetch result: decode: boom")
	}))

	rec := postWebhook(h, `{"type":"result-added","result":{"id":3,"user_id":1}}`, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	got := findLog(t, logs(), "concept2 webhook: process result failed")
	if got["level"] != "ERROR" {
		t.Errorf("level = %v, want ERROR", got["level"])
	}
	if got["concept2_user_id"] != float64(1) || got["result_id"] != float64(3) {
		t.Errorf("log = %v, want concept2_user_id 1, result_id 3", got)
	}
	if !strings.Contains(got["error"].(string), "decode: boom") {
		t.Errorf("error = %v, want it to carry the underlying reason", got["error"])
	}
}

// A panic anywhere in processing must still leave a production-visible log
// naming the dropped result, and must not take down the request.
func TestWebhookConcept2_ProcessPanicIsLogged(t *testing.T) {
	logs := captureLogs(t)
	h := NewWebhookHandler(rowingServicerFunc(func(context.Context, int64, int64) error {
		panic("render exploded")
	}))

	rec := postWebhook(h, `{"type":"result-added","result":{"id":3,"user_id":1}}`, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	got := findLog(t, logs(), "concept2 webhook: process result failed")
	if got["result_id"] != float64(3) {
		t.Errorf("result_id = %v, want 3", got["result_id"])
	}
	if !strings.Contains(got["error"].(string), "panic: render exploded") {
		t.Errorf("error = %v, want the panic value", got["error"])
	}
	for _, rec := range logs() {
		if rec["msg"] == "concept2 webhook: processing completed" {
			t.Errorf("unexpected processing-completed log after a panic: %v", rec)
		}
	}
}

func TestWebhookConcept2_NoServiceIsLogged(t *testing.T) {
	logs := captureLogs(t)
	h := NewWebhookHandler(nil)

	rec := postWebhook(h, `{"type":"result-added","result":{"id":3,"user_id":1}}`, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	got := findLog(t, logs(), "concept2 webhook: not processing — no rowing service configured")
	if got["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", got["level"])
	}
}
