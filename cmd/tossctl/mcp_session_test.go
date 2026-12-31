package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
)

// sessionToss is a fake Toss web API that records which session each request
// carried. holdAccountList, when set, blocks the account list until closed.
type sessionToss struct {
	*httptest.Server
	mu              sync.Mutex
	requests        []string // "SESSION METHOD path"
	holdAccountList chan struct{}
	held            chan struct{}
}

func newSessionToss(t *testing.T) *sessionToss {
	f := &sessionToss{held: make(chan struct{}, 1)}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie := ""
		if c, err := r.Cookie("SESSION"); err == nil {
			cookie = c.Value
		}
		f.mu.Lock()
		f.requests = append(f.requests, cookie+" "+r.Method+" "+r.URL.Path)
		hold := f.holdAccountList
		f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/account/list":
			if hold != nil {
				f.held <- struct{}{}
				<-hold
			}
			_, _ = io.WriteString(w, `{"result":{"primaryKey":"dummy-account","accountList":[]}}`)
		case "/api/v1/user/last-login-info":
			_, _ = io.WriteString(w, `{"result":{"channel":"dummy"}}`)
		case "/api/v1/margin/cert/frozen-account":
			_, _ = io.WriteString(w, `{"result":{"frozen":false}}`)
		case "/api/v2/account/unlock/accident-account/count":
			_, _ = io.WriteString(w, `{"result":0}`)
		case "/api/v1/user-price-alimy/A005930":
			_, _ = io.WriteString(w, `{"result":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *sessionToss) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	got := f.requests
	f.requests = nil
	return got
}

func (f *sessionToss) hold(ch chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdAccountList = ch
}

// mcpProcess is a running `tossctl mcp` whose session file the test rewrites.
type mcpProcess struct {
	t   *testing.T
	dir string
	in  io.Writer
	out *bufio.Reader
}

func startMCP(t *testing.T, backend, sessionJSON string, setup ...func(dir string)) *mcpProcess {
	t.Helper()
	cmd := cliProcess(t, backend, "", "mcp")
	p := &mcpProcess{t: t, dir: cmd.Args[2]}
	if sessionJSON != "" {
		p.writeSession(sessionJSON)
	}
	for _, f := range setup {
		f(p.dir)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("mcp process: %v", err)
		}
	})
	p.in, p.out = in, bufio.NewReader(out)
	p.call("auth_status", "") // startup, which reads config.json, is over
	return p
}

func (p *mcpProcess) sessionFile() string { return filepath.Join(p.dir, "session.json") }

// writeSession replaces the file by rename, as every tossctl login does.
func (p *mcpProcess) writeSession(content string) {
	p.t.Helper()
	tmp := p.sessionFile() + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(tmp, p.sessionFile()); err != nil {
		p.t.Fatal(err)
	}
}

func (p *mcpProcess) send(operation, params string) {
	p.t.Helper()
	if _, err := io.WriteString(p.in, callOperation(operation, params)+"\n"); err != nil {
		p.t.Fatal(err)
	}
}

func (p *mcpProcess) receive() (string, bool) {
	p.t.Helper()
	line, err := p.out.ReadString('\n')
	if err != nil {
		p.t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &resp); err != nil || len(resp.Result.Content) == 0 {
		p.t.Fatalf("unexpected response %q: %v", line, err)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func (p *mcpProcess) call(operation, params string) (string, bool) {
	p.t.Helper()
	p.send(operation, params)
	return p.receive()
}

func dummySession(cookie string, expires time.Time) string {
	return fmt.Sprintf(`{"provider":"test","cookies":{"SESSION":%q},"headers":{"App-Version":"v1","Browser-Tab-Id":"dummy"},"retrieved_at":"2026-01-01T00:00:00Z","expires_at":%q}`,
		cookie, expires.Format(time.RFC3339))
}

// Logging in, switching accounts, and logging out must all take effect in a
// server that is already running.
func TestMCPFollowsTheSessionFile(t *testing.T) {
	toss := newSessionToss(t)
	p := startMCP(t, toss.URL, "")
	later := time.Now().Add(time.Hour)

	expect := func(step, cookie string) {
		t.Helper()
		text, isErr := p.call("price_alerts", `"symbol":"A005930"`)
		requests := toss.take()
		status, _ := p.call("auth_status", "")
		var auth struct {
			WTS struct {
				Connected bool `json:"connected"`
			} `json:"wts"`
			Official struct {
				Connected bool `json:"connected"`
			} `json:"official"`
		}
		if err := json.Unmarshal([]byte(status), &auth); err != nil {
			t.Fatal(err)
		}
		if !auth.Official.Connected {
			t.Errorf("%s: official credentials were lost", step)
		}
		if auth.WTS.Connected != (cookie != "") {
			t.Errorf("%s: auth_status = %s", step, status)
		}
		if cookie == "" {
			if !isErr || !strings.Contains(text, "tossctl auth login") || len(requests) != 0 {
				t.Errorf("%s: want a login error without requests, got %q %v", step, text, requests)
			}
			return
		}
		if want := cookie + " GET /api/v1/user-price-alimy/A005930"; isErr || !slices.Equal(requests, []string{want}) {
			t.Errorf("%s: want only %q, got %v (%s)", step, want, requests, text)
		}
	}

	expect("not logged in", "")
	p.writeSession(dummySession("session-a", later))
	expect("logged in", "session-a")
	p.writeSession(dummySession("session-b", later))
	expect("other session", "session-b")
	p.writeSession(dummySession("session-b", time.Now().Add(-time.Minute)))
	expect("expired", "")
	p.writeSession(dummySession("session-b", later))
	expect("extended", "session-b")
	// Never keep using a session the file no longer describes.
	for _, broken := range []string{"", `{"provider":"test","cookies":{"SESS`, "null", "{}"} {
		p.writeSession(broken)
		expect(fmt.Sprintf("broken file %q", broken), "")
	}
	p.writeSession(dummySession("session-c", later))
	expect("repaired", "session-c")
	if err := os.Remove(p.sessionFile()); err != nil {
		t.Fatal(err)
	}
	expect("logged out", "")
}

// A session file broken at startup is a login problem, not a reason to die.
func TestMCPStartsWithBrokenSessionFile(t *testing.T) {
	toss := newSessionToss(t)
	p := startMCP(t, toss.URL, `{"provider":`)
	if text, isErr := p.call("price_alerts", `"symbol":"A005930"`); !isErr || !strings.Contains(text, "tossctl auth login") {
		t.Fatalf("broken session: %s", text)
	}
	p.writeSession(dummySession("session-a", time.Now().Add(time.Hour)))
	if text, isErr := p.call("price_alerts", `"symbol":"A005930"`); isErr {
		t.Fatalf("after login: %s", text)
	}
}

// A reader that catches the file mid-write waits for the writer to finish.
func TestMCPWaitsForSessionFileBeingWritten(t *testing.T) {
	toss := newSessionToss(t)
	p := startMCP(t, toss.URL, dummySession("session-a", time.Now().Add(time.Hour)))
	full := dummySession("session-b", time.Now().Add(time.Hour))
	if err := os.WriteFile(p.sessionFile(), []byte(full[:40]), 0o600); err != nil {
		t.Fatal(err)
	}
	p.send("price_alerts", `"symbol":"A005930"`)
	time.Sleep(30 * time.Millisecond)
	if err := os.WriteFile(p.sessionFile(), []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, isErr := p.receive(); isErr {
		t.Fatalf("half-written file: %s", text)
	}
	if got := toss.take(); !slices.Equal(got, []string{"session-b GET /api/v1/user-price-alimy/A005930"}) {
		t.Fatalf("requests = %v", got)
	}
}

// A call that is already running finishes with the session it started with.
func TestMCPCallKeepsItsSession(t *testing.T) {
	toss := newSessionToss(t)
	later := time.Now().Add(time.Hour)
	p := startMCP(t, toss.URL, dummySession("session-a", later))
	release := make(chan struct{})
	toss.hold(release)
	p.send("account_access_status", "")
	<-toss.held
	p.writeSession(dummySession("session-b", later))
	toss.hold(nil)
	close(release)
	first, isErr := p.receive()
	if isErr {
		t.Fatalf("running call failed: %s", first)
	}
	requests := toss.take()
	if len(requests) != 4 {
		t.Fatalf("requests = %v", requests)
	}
	for _, r := range requests {
		if !strings.HasPrefix(r, "session-a ") {
			t.Errorf("running call used another session: %v", requests)
		}
	}
	second, isErr := p.call("account_access_status", "")
	if isErr {
		t.Fatalf("next call failed: %s", second)
	}
	for _, r := range toss.take() {
		if !strings.HasPrefix(r, "session-b ") {
			t.Errorf("next call used the old session: %s", r)
		}
	}
	if first == second {
		t.Error("account scope must differ between sessions")
	}
}

// A preview approved under one session must not execute under the next, even
// when both accounts are in the same state.
func TestMCPConfirmTokenDoesNotCrossSessions(t *testing.T) {
	toss := newSessionToss(t)
	later := time.Now().Add(time.Hour)
	p := startMCP(t, toss.URL, dummySession("session-a", later))
	const alert = `"symbol":"A005930","price":70000,"currency":"KRW"`
	text, isErr := p.call("price_alert_add", alert)
	var preview struct {
		ConfirmToken string `json:"confirm_token"`
	}
	if err := json.Unmarshal([]byte(text), &preview); isErr || err != nil || preview.ConfirmToken == "" {
		t.Fatalf("preview: %s", text)
	}
	p.writeSession(dummySession("session-b", later))
	text, isErr = p.call("price_alert_add", alert+`,"execute":true,"confirm":"`+preview.ConfirmToken+`"`)
	if !isErr || !strings.Contains(text, "confirmation token mismatch") {
		t.Errorf("old token was accepted: %s", text)
	}
	for _, r := range toss.take() {
		if strings.Contains(r, " POST ") {
			t.Errorf("a write reached the server: %s", r)
		}
	}
}

// Only the web session is reloaded: trading settings and official keys stay as
// they were when the user started the server.
func TestMCPDoesNotReloadTradingConfig(t *testing.T) {
	toss := newSessionToss(t)
	p := startMCP(t, toss.URL, "")
	if err := os.WriteFile(filepath.Join(p.dir, "config.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p.writeSession(dummySession("session-a", time.Now().Add(time.Hour)))
	text, isErr := p.call("place_order", orderParams)
	if isErr || !strings.Contains(text, `"mutation_ready": true`) {
		t.Fatalf("trading config changed with the session: %s", text)
	}
}

// Update notices start with the login, even when the server was up before it.
func TestMCPChecksForUpdatesAfterLateLogin(t *testing.T) {
	toss := newSessionToss(t)
	p := startMCP(t, toss.URL, "", func(dir string) {
		cfg := fmt.Sprintf(`{"schema_version":%d,"openapi":{"enabled":false},"update_check":{"enabled":true}}`, config.SchemaVersion)
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	checks := func() int {
		n := 0
		for _, r := range toss.take() {
			if strings.Contains(r, "/releases") {
				n++
			}
		}
		return n
	}
	p.call("auth_status", "")
	if n := checks(); n != 0 {
		t.Errorf("checked %d times without any credential", n)
	}
	p.writeSession(dummySession("session-a", time.Now().Add(time.Hour)))
	p.call("auth_status", "")
	if checks() == 0 {
		t.Error("no update check after login")
	}
}
