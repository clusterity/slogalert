# slogalert

An `slog.Handler` that mirrors `ERROR`-level (or higher) log records to a chat
webhook (Google Chat, Slack, or anything that accepts a JSON body) while passing
every record through to an inner handler unchanged.

Wrap it once at logger setup and existing `slog.Error(...)` calls start
alerting; no call-site changes needed.

## Install

```sh
go get github.com/clusterity/slogalert
```

## Use

```go
import (
	"log/slog"
	"os"

	"github.com/clusterity/slogalert"
)

func setupLogging(webhook string) {
	var h slog.Handler = slog.NewJSONHandler(os.Stdout, nil)

	// Enable alerting only when a webhook is configured (e.g. in production).
	h = slogalert.NewHandler(h, slogalert.Options{
		WebhookURL:  webhook, // empty -> NewHandler returns the inner handler unchanged
		ServiceName: "hindsight",
	})

	slog.SetDefault(slog.New(h))
}
```

`slogalert` is config-agnostic: it reads no environment variables. Each caller
decides when to enable it and where the webhook comes from.

## Options

| Field | Default | Notes |
|-------|---------|-------|
| `WebhookURL` | none | Required. Empty returns the inner handler unchanged. |
| `ServiceName` | `""` | Shown in the formatted alert. |
| `MinLevel` | `slog.LevelError` | A `slog.Leveler`; pass `slog.LevelWarn` to lower it. |
| `Debounce` | `time.Minute` | Collapses repeat alerts with the same message. Negative disables. |
| `Format` | `GoogleChatText` | Renders the request body; swap for Slack blocks, Discord, etc. |
| `Client` | `&http.Client{Timeout: 10s}` | The HTTP client used to POST. |

## Behaviour

- Sends run in a detached goroutine, so logging never blocks on the webhook.
- Debouncing is keyed on the message string and applied before a goroutine is
  spawned, so repeat-error floods stay cheap.
- Sends are fire-and-forget: in-flight alerts are dropped if the process exits.
- Webhook failures are swallowed so alerting can't break logging.

## Custom formatter

```go
slogalert.Options{
	WebhookURL: webhook,
	Format: func(e slogalert.Event) ([]byte, error) {
		return json.Marshal(map[string]any{
			"text": fmt.Sprintf("[%s] %s: %s", e.Service, e.Level, e.Message),
		})
	},
}
```

## License

MIT
