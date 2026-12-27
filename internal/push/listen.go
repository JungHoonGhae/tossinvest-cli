// Package push subscribes to the Toss Securities SSE notification channel.
// See docs/reverse-engineering/push-events.md for the channel and event taxonomy.
package push

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

const (
	defaultStreamURL = "https://sse-message.tossinvest.com/api/v1/wts-notification"
	initialBackoff   = 2 * time.Second
	maxBackoff       = 60 * time.Second
	// 이만큼 유지된 연결은 정상으로 보고 대기 시간을 처음으로 되돌린다.
	healthyThreshold = time.Minute
	// 서버는 ~2초 간격으로 하트비트 코멘트를 보내므로, 이 시간 동안 한 바이트도
	// 오지 않으면 반개방(half-open) stall 로 보고 재연결한다. 넉넉히 30배수.
	defaultIdleTimeout = 60 * time.Second
)

var ErrNoSession = errors.New("push: no active session cookies")

// ErrPushUnauthorized marks an SSE open the server refused for credentials
// reasons (401/403: expired session or unlisted IP). Reconnecting with the
// same cookies cannot fix it, so ListenWithRetry returns it instead of
// looping forever on a 60s cadence.
var ErrPushUnauthorized = errors.New("push: stream unauthorized")

// errIdleTimeout fires when the SSE wire goes silent past idleTimeout:
// typically a half-open TCP stall where scanner.Scan would block forever.
var errIdleTimeout = errors.New("push: stream idle timeout")

// errConnectionClose signals Toss's graceful `event: connection-close` frame,
// emitted every few minutes. After a healthy connection the retry loop
// reconnects immediately so a routine hand-off is not treated as an outage; a
// close right after connecting still backs off.
var errConnectionClose = errors.New("push: server requested reconnect")

type Event struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name,omitempty"`
	Type     string         `json:"type"`
	Msg      map[string]any `json:"msg,omitempty"`
	Raw      map[string]any `json:"raw,omitempty"`
	Received time.Time      `json:"received"`
}

type Listener struct {
	session     *session.Session
	streamURL   string
	httpClient  *http.Client
	logf        func(format string, args ...any)
	idleTimeout time.Duration
}

type Option func(*Listener)

func WithStreamURL(u string) Option {
	return func(l *Listener) { l.streamURL = u }
}

// WithHTTPClient swaps the underlying HTTP client. The client must have no
// Timeout because the SSE stream is long-lived.
func WithHTTPClient(c *http.Client) Option {
	return func(l *Listener) { l.httpClient = c }
}

func WithLogger(logf func(string, ...any)) Option {
	return func(l *Listener) { l.logf = logf }
}

func NewListener(sess *session.Session, opts ...Option) *Listener {
	l := &Listener{
		session:     sess,
		streamURL:   defaultStreamURL,
		httpClient:  &http.Client{},
		logf:        func(string, ...any) {},
		idleTimeout: defaultIdleTimeout,
	}
	for _, opt := range opts {
		opt(l)
	}
	if l.idleTimeout <= 0 {
		l.idleTimeout = defaultIdleTimeout
	}
	return l
}

func (l *Listener) Listen(ctx context.Context, handler func(Event)) error {
	if l.session == nil || len(l.session.Cookies) == 0 {
		return ErrNoSession
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.streamURL, nil)
	if err != nil {
		return fmt.Errorf("push: build request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	// The session is tied to the browser that logged in: send its User-Agent.
	userAgent := l.session.Headers["User-Agent"]
	if userAgent == "" {
		userAgent = tossclient.DefaultBrowserUserAgent
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://www.tossinvest.com/")
	req.Header.Set("Origin", "https://www.tossinvest.com")
	for name, value := range l.session.Cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}

	resp, err := l.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("push: open stream: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: HTTP %d (session expired or IP not allowed)", ErrPushUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("push: stream returned HTTP %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		return fmt.Errorf("push: unexpected content-type %q", ct)
	}

	return parseStream(newIdleReader(resp.Body, l.idleTimeout), handler)
}

func (l *Listener) ListenWithRetry(ctx context.Context, handler func(Event)) error {
	backoff := initialBackoff
	for {
		started := time.Now()
		err := l.Listen(ctx, handler)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrNoSession) || errors.Is(err, ErrPushUnauthorized) {
			return err
		}

		var wait time.Duration
		wait, backoff = reconnectDelay(backoff, time.Since(started), err)
		switch {
		case errors.Is(err, errIdleTimeout):
			l.logf("push: no data for %s, reconnecting in %s (stalled stream)", l.idleTimeout, wait)
		case errors.Is(err, errConnectionClose):
			l.logf("push: server requested graceful reconnect, reconnecting in %s", wait)
		case err != nil:
			l.logf("push: stream error, reconnecting in %s: %v", wait, err)
		default:
			l.logf("push: stream closed by server, reconnecting in %s", wait)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// reconnectDelay returns how long to wait before reconnecting and the backoff
// for the disconnect after that. A connection that stayed up for
// healthyThreshold resets the backoff, and its graceful hand-off or idle stall
// reconnects at once. Short-lived connections always wait and keep backing
// off, however they ended.
func reconnectDelay(backoff, uptime time.Duration, err error) (wait, next time.Duration) {
	if uptime >= healthyThreshold {
		if errors.Is(err, errConnectionClose) || errors.Is(err, errIdleTimeout) {
			return 0, initialBackoff
		}
		backoff = initialBackoff
	}
	return backoff, min(backoff*2, maxBackoff)
}

// idleReader errors when the wrapped stream delivers no bytes within timeout.
// SSE heartbeats arrive every couple of seconds, so a silent wire is a
// half-open stall where scanner.Scan would otherwise block forever. Each
// successful Read restarts the deadline; the reader is abandoned on timeout
// (the caller closes the body, which unblocks the in-flight Read).
type idleReader struct {
	r       io.Reader
	timeout time.Duration
}

func newIdleReader(r io.Reader, timeout time.Duration) *idleReader {
	return &idleReader{r: r, timeout: timeout}
}

func (w *idleReader) Read(p []byte) (int, error) {
	type result struct {
		n   int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		n, err := w.r.Read(p)
		ch <- result{n, err}
	}()
	timer := time.NewTimer(w.timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.n, res.err
	case <-timer.C:
		return 0, errIdleTimeout
	}
}

func parseStream(r io.Reader, handler func(Event)) error {
	scanner := bufio.NewScanner(r)
	// Toss events are tiny (<400B observed); 1MB is defensive headroom.
	scanner.Buffer(make([]byte, 0, 4096), 1024*1024)

	var (
		id        string
		eventName string
		dataBuf   strings.Builder
		hasData   bool
		gotClose  bool
	)
	flush := func() {
		defer func() {
			id = ""
			eventName = ""
			dataBuf.Reset()
			hasData = false
		}()
		if eventName == "connection-close" {
			gotClose = true
			return
		}
		if !hasData {
			return
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(dataBuf.String()), &parsed); err != nil {
			return
		}
		ev := Event{
			ID:       id,
			Name:     eventName,
			Received: time.Now().UTC(),
			Raw:      parsed,
		}
		if t, ok := parsed["type"].(string); ok {
			ev.Type = t
		}
		if m, ok := parsed["msg"].(map[string]any); ok {
			ev.Msg = m
		}
		handler(ev)
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			if gotClose {
				return errConnectionClose
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field = line
			value = ""
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			id = value
		case "event":
			eventName = value
		case "data":
			if hasData {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(value)
			hasData = true
		}
	}

	flush()
	if gotClose {
		return errConnectionClose
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("push: read stream: %w", err)
	}
	return nil
}
