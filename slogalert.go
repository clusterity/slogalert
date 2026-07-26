// Package slogalert provides an slog.Handler that mirrors error-level records
// to a chat webhook (Google Chat, Slack, or any JSON endpoint) while passing
// every record to an inner handler.
package slogalert

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	defaultDebounce = time.Minute
	defaultTimeout  = 10 * time.Second
)

type (
	// Options configures a Handler. Only WebhookURL is required.
	Options struct {
		WebhookURL  string
		ServiceName string

		// MinLevel is the level at or above which records alert.
		// Nil defaults to slog.LevelError.
		MinLevel slog.Leveler

		// Debounce collapses repeat alerts with the same message.
		// Zero defaults to one minute; negative disables debouncing.
		Debounce time.Duration

		// Format renders the webhook request body. Nil defaults to GoogleChatText.
		Format FormatFunc

		// Client posts the alert. Nil defaults to a client with a 10s timeout.
		Client *http.Client
	}

	core struct {
		webhookURL  string
		serviceName string
		minLevel    slog.Level
		debounce    time.Duration
		format      FormatFunc
		client      *http.Client
		timeout     time.Duration

		mu       sync.Mutex
		lastSent map[string]time.Time

		afterSend func(error) // test hook
	}

	// Handler decorates an inner handler, mirroring records at or above MinLevel
	// to the webhook.
	Handler struct {
		core  *core
		inner slog.Handler
		attrs []slog.Attr
	}
)

var _ slog.Handler = (*Handler)(nil)

// NewHandler wraps inner to also send records at or above MinLevel to the
// webhook. An empty WebhookURL returns inner unchanged.
func NewHandler(inner slog.Handler, opts Options) slog.Handler {
	if opts.WebhookURL == "" {
		return inner
	}

	min := slog.LevelError
	if opts.MinLevel != nil {
		min = opts.MinLevel.Level()
	}
	debounce := opts.Debounce
	if debounce == 0 {
		debounce = defaultDebounce
	}
	format := opts.Format
	if format == nil {
		format = GoogleChatText
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}
	timeout := client.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	return &Handler{
		core: &core{
			webhookURL:  opts.WebhookURL,
			serviceName: opts.ServiceName,
			minLevel:    min,
			debounce:    debounce,
			format:      format,
			client:      client,
			timeout:     timeout,
			lastSent:    make(map[string]time.Time),
		},
		inner: inner,
	}
}

// Enabled reports whether the inner handler accepts level or level alerts.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.core.minLevel || h.inner.Enabled(ctx, level)
}

// Handle passes the record to inner and, at or above MinLevel, sends an alert.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.inner.Enabled(ctx, r.Level) {
		err = h.inner.Handle(ctx, r)
	}
	if r.Level >= h.core.minLevel {
		h.dispatch(r)
	}
	return err
}

// WithAttrs returns a new Handler with the given attributes.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)
	return &Handler{core: h.core, inner: h.inner.WithAttrs(attrs), attrs: merged}
}

// WithGroup returns a new Handler qualified with the given group.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &Handler{core: h.core, inner: h.inner.WithGroup(name), attrs: h.attrs}
}

func (h *Handler) dispatch(r slog.Record) {
	if !h.core.allow(r.Message) {
		return
	}

	attrs := make([]slog.Attr, 0, len(h.attrs)+r.NumAttrs())
	attrs = append(attrs, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})

	go h.core.send(Event{
		Time:    r.Time,
		Level:   r.Level,
		Message: r.Message,
		Service: h.core.serviceName,
		Attrs:   attrs,
	})
}

func (c *core) allow(key string) bool {
	if c.debounce < 0 {
		return true
	}
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()
	if last, ok := c.lastSent[key]; ok && now.Sub(last) < c.debounce {
		return false
	}
	c.lastSent[key] = now
	for k, t := range c.lastSent {
		if now.Sub(t) > 2*c.debounce {
			delete(c.lastSent, k)
		}
	}
	return true
}

func (c *core) send(e Event) {
	var err error
	if c.afterSend != nil {
		defer func() { c.afterSend(err) }()
	}

	body, err := c.format(e)
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhookURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= http.StatusMultipleChoices {
		err = fmt.Errorf("slogalert: webhook returned status %d", resp.StatusCode)
	}
}
