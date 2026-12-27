package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
)

// fakeBackendEnv turns the test binary into tossctl itself, with every
// outgoing request sent to a fake Toss server. See runAsCLIWithFakeBackend.
const fakeBackendEnv = "TOSSCTL_TEST_FAKE_BACKEND"

const processTestToken = "process-test-token-0123456789-0123456789"

type fakeBackendTransport struct{ target *url.URL }

func (f fakeBackendTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = f.target.Scheme, f.target.Host, f.target.Host
	return (&http.Transport{}).RoundTrip(r)
}

// runAsCLIWithFakeBackend is called from TestMain and does not return when the
// process was started as a CLI child.
func runAsCLIWithFakeBackend() {
	backend := os.Getenv(fakeBackendEnv)
	if backend == "" {
		return
	}
	target, err := url.Parse(backend)
	if err != nil {
		panic(err)
	}
	http.DefaultTransport = fakeBackendTransport{target}
	main()
	os.Exit(0)
}

type fakeToss struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
}

func newFakeToss(t *testing.T) *fakeToss {
	f := &fakeToss{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
		case "/api/v1/accounts":
			_, _ = io.WriteString(w, `{"result":[{"accountNo":"000-00","accountSeq":7,"accountType":"BROKERAGE"}]}`)
		case "/api/v1/orders":
			_, _ = io.WriteString(w, `{"result":{"orderId":"ORD-1"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeToss) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// cliProcess prepares a real tossctl process with dummy credentials and
// trading fully enabled, isolated from the user's own config and environment.
func cliProcess(t *testing.T, backend, token string, args ...string) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	cfg, err := json.Marshal(config.File{
		SchemaVersion: config.SchemaVersion,
		Trading:       config.Trading{Place: true, Sell: true, Cancel: true, Amend: true, Conditional: true, AllowLiveOrderActions: true},
		OpenAPI:       config.OpenAPI{Enabled: true, Prefer: "auto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{"--config-dir", dir}, args...)...)
	cmd.Env = []string{
		"HOME=" + dir, "USERPROFILE=" + dir, "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		"TOSSCTL_LANG=en", "TOSSCTL_OPENAPI_KEY=dummy-key", "TOSSCTL_OPENAPI_SECRET=dummy-secret",
		fakeBackendEnv + "=" + backend,
	}
	if token != "" {
		cmd.Env = append(cmd.Env, mcpTokenEnv+"="+token)
	}
	return cmd
}

const orderParams = `"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD"`

func callOperation(operation, params string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"` + operation + `","params":{` + params + `}}}}`
}

// stdioCall runs one message through a fresh `tossctl mcp` process.
func stdioCall(t *testing.T, backend, message string) string {
	t.Helper()
	cmd := cliProcess(t, backend, "", "mcp")
	cmd.Stdin = strings.NewReader(message + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("stdio server: %v\n%s", err, stderr.String())
	}
	return string(out)
}

func TestMCPHTTPProcess(t *testing.T) {
	toss := newFakeToss(t)

	// stdio is unchanged: with trading enabled it still previews and places.
	preview := stdioCall(t, toss.URL, callOperation("place_order", orderParams))
	match := regexp.MustCompile(`confirm_token\\": \\"([^\\]+)`).FindStringSubmatch(preview)
	if match == nil {
		t.Fatalf("stdio preview has no confirm token: %s", preview)
	}
	execute := callOperation("place_order", orderParams+`,"execute":true,"confirm":"`+match[1]+`"`)
	if out := stdioCall(t, toss.URL, execute); !strings.Contains(out, "ORD-1") || toss.count("POST /api/v1/orders") != 1 {
		t.Fatalf("stdio order did not reach the backend: %s", out)
	}

	cmd := cliProcess(t, toss.URL, processTestToken, "mcp", "--http", "--port", "0")
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	endpointCh, logCh := make(chan string, 1), make(chan string, 1)
	go func() {
		var log strings.Builder
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			log.WriteString(scanner.Text() + "\n")
			if _, endpoint, ok := strings.Cut(scanner.Text(), "listening on "); ok {
				endpointCh <- endpoint
			}
		}
		logCh <- log.String()
	}()
	var endpoint string
	select {
	case endpoint = <-endpointCh:
	case log := <-logCh:
		t.Fatalf("server exited early: %s", log)
	case <-time.After(20 * time.Second):
		t.Fatal("server did not start")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatalf("endpoint %q must be on 127.0.0.1", endpoint)
	}

	post := func(message string, edit func(*http.Request)) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(message))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+processTestToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		if edit != nil {
			edit(req)
		}
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	read := callOperation("accounts", "")
	before := toss.count("GET /api/v1/accounts")
	for name, tc := range map[string]struct {
		edit func(*http.Request)
		want int
	}{
		"no token":     {func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		"wrong token":  {func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") }, 401},
		"wrong host":   {func(r *http.Request) { r.Host = "evil.example" }, 403},
		"wrong origin": {func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
	} {
		if status, body := post(read, tc.edit); status != tc.want {
			t.Errorf("%s: status %d, want %d: %s", name, status, tc.want, body)
		}
	}
	if toss.count("GET /api/v1/accounts") != before {
		t.Error("a refused request reached the backend")
	}
	if status, body := post(read, nil); status != 200 || !strings.Contains(body, "BROKERAGE") {
		t.Errorf("read: %d %s", status, body)
	}
	// The confirm token is valid for this exact order, yet HTTP must refuse it.
	for _, message := range []string{execute, callOperation("place_order", orderParams), callOperation("cancel_order", `"order_id":"ORD-1"`)} {
		if _, body := post(message, nil); !strings.Contains(body, "not available on this read-only server") {
			t.Errorf("write was not refused: %s", body)
		}
	}
	if n := toss.count("POST /api/v1/orders"); n != 1 {
		t.Errorf("order endpoint called %d times, want only the stdio call", n)
	}

	if runtime.GOOS == "windows" {
		return // no portable interrupt
	}
	_ = cmd.Process.Signal(os.Interrupt)
	log := <-logCh
	if err := cmd.Wait(); err != nil {
		t.Errorf("interrupt should stop the server cleanly: %v", err)
	}
	if strings.Contains(log+stdout.String(), processTestToken) || strings.Contains(log+stdout.String(), "wrong") {
		t.Errorf("a token leaked into the output: %s", log)
	}
}

func TestMCPHTTPRefusesToStart(t *testing.T) {
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for name, tc := range map[string]struct {
		token string
		args  []string
		want  string
	}{
		"no token":            {"", []string{"--http"}, mcpTokenEnv},
		"short token":         {"hunter2-secret", []string{"--http"}, "at least 32"},
		"token flag":          {"", []string{"--http", "--token=" + processTestToken}, "unknown flag"},
		"non-loopback listen": {processTestToken, []string{"--http", "--host=0.0.0.0"}, "unknown flag"},
		"port in use":         {processTestToken, []string{"--http", "--port", fmt.Sprint(busy.Addr().(*net.TCPAddr).Port)}, "in use"},
		"port without http":   {"", []string{"--port", "1"}, "requires --http"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "port in use" && runtime.GOOS == "windows" {
				t.Skip("different OS error text")
			}
			out, err := cliProcess(t, "http://127.0.0.1:1", tc.token, append([]string{"mcp"}, tc.args...)...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("err=%v output=%s", err, out)
			}
			if strings.Contains(string(out), processTestToken) || strings.Contains(string(out), "hunter2") {
				t.Fatalf("token leaked: %s", out)
			}
		})
	}
}
