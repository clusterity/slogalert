package slogalert

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type captureServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	got    chan struct{}
}

func newCaptureServer(t *testing.T) *captureServer {
	t.Helper()
	cs := &captureServer{got: make(chan struct{}, 64)}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cs.mu.Lock()
		cs.bodies = append(cs.bodies, string(b))
		cs.mu.Unlock()
		cs.got <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *captureServer) count() int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.bodies)
}

func newTestHandler(t *testing.T, url string, opts Options) (slog.Handler, <-chan error) {
	t.Helper()
	opts.WebhookURL = url
	base := slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})
	h := NewHandler(base, opts).(*Handler)
	sent := make(chan error, 64)
	h.core.afterSend = func(err error) { sent <- err }
	return h, sent
}

func waitSend(t *testing.T, sent <-chan error) {
	t.Helper()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for webhook send")
	}
}

func TestAlertsOnError(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{ServiceName: "svc"})
	log := slog.New(h)

	log.Error("boom", "user_id", 42)
	waitSend(t, sent)

	if cs.count() != 1 {
		t.Fatalf("want 1 send, got %d", cs.count())
	}
	var payload map[string]string
	cs.mu.Lock()
	body := cs.bodies[0]
	cs.mu.Unlock()
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload not JSON: %v", err)
	}
	for _, want := range []string{"boom", "svc", "user_id", "42"} {
		if !strings.Contains(payload["text"], want) {
			t.Errorf("payload missing %q: %s", want, payload["text"])
		}
	}
}

func TestBelowMinLevelDoesNotSend(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{})
	log := slog.New(h)

	log.Warn("just a warning")
	log.Info("fyi")

	select {
	case <-sent:
		t.Fatal("sub-threshold record should not alert")
	case <-time.After(200 * time.Millisecond):
	}
	if cs.count() != 0 {
		t.Fatalf("want 0 sends, got %d", cs.count())
	}
}

func TestCustomMinLevel(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{MinLevel: slog.LevelWarn})
	log := slog.New(h)

	log.Warn("warn-worthy")
	waitSend(t, sent)
	if cs.count() != 1 {
		t.Fatalf("want 1 send, got %d", cs.count())
	}
}

func TestDebounceCollapsesRepeats(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{Debounce: time.Hour})
	log := slog.New(h)

	log.Error("same message")
	waitSend(t, sent)
	log.Error("same message")
	log.Error("same message")

	select {
	case <-sent:
		t.Fatal("duplicate within debounce window should be suppressed")
	case <-time.After(200 * time.Millisecond):
	}
	if cs.count() != 1 {
		t.Fatalf("want 1 send after debounce, got %d", cs.count())
	}
}

func TestDebounceDisabled(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{Debounce: -1})
	log := slog.New(h)

	for range 3 {
		log.Error("repeat")
		waitSend(t, sent)
	}
	if cs.count() != 3 {
		t.Fatalf("want 3 sends with debounce disabled, got %d", cs.count())
	}
}

func TestDistinctMessagesEachSend(t *testing.T) {
	cs := newCaptureServer(t)
	h, sent := newTestHandler(t, cs.URL, Options{Debounce: time.Hour})
	log := slog.New(h)

	log.Error("alpha")
	waitSend(t, sent)
	log.Error("beta")
	waitSend(t, sent)
	if cs.count() != 2 {
		t.Fatalf("want 2 sends for distinct messages, got %d", cs.count())
	}
}

func TestEmptyWebhookReturnsInner(t *testing.T) {
	base := slog.NewJSONHandler(io.Discard, nil)
	got := NewHandler(base, Options{})
	if got != base {
		t.Fatal("empty WebhookURL should return the inner handler unchanged")
	}
}

func TestCustomFormatter(t *testing.T) {
	cs := newCaptureServer(t)
	var called atomic.Bool
	h, sent := newTestHandler(t, cs.URL, Options{
		Format: func(e Event) ([]byte, error) {
			called.Store(true)
			return json.Marshal(map[string]string{"content": e.Message})
		},
	})
	slog.New(h).Error("hello")
	waitSend(t, sent)

	if !called.Load() {
		t.Fatal("custom formatter was not used")
	}
	cs.mu.Lock()
	body := cs.bodies[0]
	cs.mu.Unlock()
	if !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("unexpected body: %s", body)
	}
}

func TestCloneNoRace(t *testing.T) {
	cs := newCaptureServer(t)
	h, _ := newTestHandler(t, cs.URL, Options{Debounce: time.Millisecond})
	root := slog.New(h)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			l := root.With("worker", i).WithGroup("g")
			for j := range 50 {
				l.Error("msg", "j", j)
			}
		}(i)
	}
	wg.Wait()
}

func TestEnabledStaysOnForAlertLevel(t *testing.T) {
	base := slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})
	h := NewHandler(base, Options{WebhookURL: "http://x", MinLevel: slog.LevelWarn})
	if !h.Enabled(context.Background(), slog.LevelWarn) {
		t.Fatal("Enabled should stay true for alert-level records")
	}
}

func TestInnerNotEmittedBelowItsLevel(t *testing.T) {
	cs := newCaptureServer(t)
	var buf syncBuffer
	base := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})
	h := NewHandler(base, Options{WebhookURL: cs.URL, MinLevel: slog.LevelWarn}).(*Handler)
	sent := make(chan error, 4)
	h.core.afterSend = func(err error) { sent <- err }

	slog.New(h).Warn("warn below inner error level")
	waitSend(t, sent)

	if got := buf.String(); got != "" {
		t.Fatalf("inner handler should not emit a sub-level record, wrote: %q", got)
	}
	if cs.count() != 1 {
		t.Fatalf("want 1 alert, got %d", cs.count())
	}
}

func TestFormatErrorSkipsSend(t *testing.T) {
	cs := newCaptureServer(t)
	wantErr := errors.New("format boom")
	h, sent := newTestHandler(t, cs.URL, Options{
		Format: func(Event) ([]byte, error) { return nil, wantErr },
	})
	slog.New(h).Error("x")

	select {
	case err := <-sent:
		if !errors.Is(err, wantErr) {
			t.Fatalf("afterSend err = %v, want %v", err, wantErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for send goroutine")
	}
	if cs.count() != 0 {
		t.Fatalf("format error must skip the POST, got %d sends", cs.count())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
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
