package telemetry

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"time"
)

// Endpoint is the collector URL, set at build time with
// -ldflags "-X .../internal/telemetry.Endpoint=https://...". It is empty by
// default, which disables both the question and the sending. There is no
// runtime override, so nothing on the machine can redirect events.
var Endpoint = ""

// SenderArg makes the binary read one event from stdin and send it. It is not a
// user command; main handles it before the command tree exists.
const SenderArg = "__telemetry-send"

const sendTimeout = 2 * time.Second

// Configured reports whether this build has a usable collector.
func Configured() bool {
	u, err := url.Parse(Endpoint)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback()
}

// SendDetached hands the event to a child process and returns without waiting,
// so a slow or dead collector cannot delay the command that just finished.
func SendDetached(e Event) {
	body, err := e.Encode()
	if err != nil || !Configured() {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(self, SenderArg)
	cmd.Env = senderEnv(os.LookupEnv)
	// Stdout and stderr stay nil (the null device): the child must not hold a
	// pipe open that the caller of tossctl is reading.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer stdin.Close()
	if cmd.Start() != nil {
		return
	}
	_, _ = stdin.Write(body) // far smaller than any pipe buffer, so never blocks
	_ = cmd.Process.Release()
}

// RunSender is the child side. The body is decoded and validated again, so the
// child can only ever send a well-formed event.
func RunSender(r io.Reader) {
	if e, err := decode(r); err == nil {
		Send(context.Background(), e)
	}
}

// Send posts one event and drops it on any failure. There are no retries.
func Send(ctx context.Context, e Event) {
	body, err := e.Encode()
	if err != nil || !Configured() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tossctl")
	client := &http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

// senderEnv passes on only what the network stack needs, keeping API keys and
// tokens in the parent's environment out of the child.
func senderEnv(lookup func(string) (string, bool)) []string {
	env := []string{}
	for _, name := range []string{
		"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "SYSTEMROOT",
	} {
		if value, ok := lookup(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}
