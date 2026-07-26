package slogalert

import (
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

type (
	// Event is the alert payload: the triggering record plus merged attrs.
	Event struct {
		Time    time.Time
		Level   slog.Level
		Message string
		Service string
		Attrs   []slog.Attr
	}

	// FormatFunc renders an Event into a webhook request body.
	FormatFunc func(Event) ([]byte, error)
)

// GoogleChatText renders a plain-text alert as {"text": ...}, the shape Google
// Chat and Slack incoming webhooks both accept.
func GoogleChatText(e Event) ([]byte, error) {
	var b strings.Builder
	b.WriteString("*")
	b.WriteString(strings.ToUpper(e.Level.String()))
	b.WriteString("* in ")
	b.WriteString(e.Service)
	b.WriteString("\nTime: ")
	b.WriteString(e.Time.Format(time.RFC3339))
	b.WriteString("\nMessage: ")
	b.WriteString(e.Message)
	for _, a := range e.Attrs {
		b.WriteString("\n")
		b.WriteString(a.Key)
		b.WriteString(": ")
		b.WriteString(a.Value.Resolve().String())
	}
	return json.Marshal(map[string]string{"text": b.String()})
}
