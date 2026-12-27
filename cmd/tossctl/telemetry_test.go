package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// Every value below is synthetic.
const (
	dummyAccount = "999-99-999999"
	dummyToken   = "sentinel-secret-token"
	dummySymbol  = "ZZSENTINEL"
)

func TestClassifyFailure(t *testing.T) {
	leaky := "account " + dummyAccount + " token " + dummyToken
	for name, tc := range map[string]struct {
		err    error
		want   telemetry.Error
		status int
	}{
		"flattened auth":     {userFacingCommandError(fmt.Errorf("x: %w", &tossclient.AuthError{StatusCode: 401})), telemetry.ErrAuthRejected, 401},
		"flattened session":  {userFacingCommandError(session.ErrNoSession), telemetry.ErrNoSession, 0},
		"flattened gate":     {userFacingTradingError(config.Paths{}, trading.ErrConfirmMismatch), telemetry.ErrTradingGate, 0},
		"flattened rejected": {userFacingPlaceError(config.Paths{}, &trading.PrepareRejectedError{StatusCode: 422, BrokerMessage: leaky}, nil), telemetry.ErrBrokerRejected, 422},
		"outcome unknown":    {userFacingPlaceError(config.Paths{}, &trading.OutcomeUnknownError{Action: "place", Err: context.DeadlineExceeded}, nil), telemetry.ErrOrderUnconfirmed, 0},
		"server":             {&tossclient.StatusError{StatusCode: 503, Endpoint: "/x/" + dummySymbol, Body: leaky}, telemetry.ErrServerStatus, 503},
		"limited":            {&tossclient.StatusError{StatusCode: 429}, telemetry.ErrRateLimited, 429},
		"official 4xx":       {&official.APIError{Code: 404, Body: leaky}, telemetry.ErrClientStatus, 404},
		"transport":          {fmt.Errorf("%w: refused", official.ErrTransport), telemetry.ErrNetwork, 0},
		"timeout":            {fmt.Errorf("%w: %w", official.ErrTransport, context.DeadlineExceeded), telemetry.ErrTimeout, 0},
		"network":            {&url.Error{Op: "Get", URL: "https://example.invalid/" + dummySymbol, Err: errors.New("refused")}, telemetry.ErrNetwork, 0},
		"decode":             {json.Unmarshal([]byte("<html>"), &struct{}{}), telemetry.ErrDecode, 0},
		"other":              {errors.New(leaky), telemetry.ErrOther, 0},
	} {
		class, status := classifyFailure(tc.err)
		if class != tc.want || status != tc.status {
			t.Errorf("%s: got %s/%d, want %s/%d", name, class, status, tc.want, tc.status)
		}
		body, err := telemetry.New("1.2.3", telemetry.CLI, "order place", telemetry.BackendWTS, class, status, 0).Encode()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, secret := range []string{dummyAccount, dummyToken, dummySymbol} {
			if strings.Contains(string(body), secret) {
				t.Errorf("%s: body leaks %q: %s", name, secret, body)
			}
		}
	}
}

func TestExplainKeepsErrorBehavior(t *testing.T) {
	err := userFacingCommandError(session.ErrNoSession)
	if err.Error() != "no active session; run `tossctl auth login`" {
		t.Errorf("message changed: %q", err)
	}
	if errors.Is(err, session.ErrNoSession) {
		t.Error("the replaced error must stay out of the error chain")
	}
	if original := errors.New("plain"); userFacingCommandError(original) != original {
		t.Error("an error that is not rewritten must be returned as is")
	}
}

// Every name the client can report must satisfy the published schema.
func TestRegisteredNamesAreEncodable(t *testing.T) {
	check := func(name string, surface telemetry.Surface) {
		if _, err := telemetry.New("1.2.3", surface, name, telemetry.BackendLocal, "", 0, 0).Encode(); err != nil {
			t.Errorf("%q cannot be reported: %v", name, err)
		}
	}
	for _, cmd := range leafCommands(newRootCmd()) {
		if name, ok := strings.CutPrefix(cmd.CommandPath(), "tossctl "); ok {
			check(name, telemetry.CLI)
		}
	}
	for _, op := range mcp.NewCatalog("paper-trading").List("", 0) {
		check(op.ID, telemetry.MCP)
	}
}

// collector is a fake collection server that a real tossctl binary, built with
// its address, reports to.
type collector struct {
	binary string
	mu     sync.Mutex
	bodies []string
	mode   string // "", "hang", "fail", "drop"
}

func (c *collector) set(mode string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mode, c.bodies = mode, nil
}

func (c *collector) received() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...)
}

func (c *collector) wait(t *testing.T, n int) []string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got := c.received(); len(got) >= n {
			return got
		}
	}
	t.Fatalf("expected %d event(s), got %q", n, c.received())
	return nil
}

// none gives a detached sender time to arrive before concluding it never ran.
func (c *collector) none(t *testing.T) {
	t.Helper()
	time.Sleep(700 * time.Millisecond)
	if got := c.received(); len(got) != 0 {
		t.Fatalf("nothing may be sent, got %q", got)
	}
}

func newCollector(t *testing.T) *collector {
	t.Helper()
	c := &collector{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, string(body))
		mode := c.mode
		c.mu.Unlock()
		for name := range r.Header {
			switch name {
			case "User-Agent", "Content-Type", "Content-Length", "Accept-Encoding", "Connection":
			default:
				t.Errorf("unexpected header %s", name)
			}
		}
		if got := r.UserAgent(); got != "tossctl" {
			t.Errorf("User-Agent = %q", got)
		}
		switch mode {
		case "hang":
			<-r.Context().Done()
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
		case "drop":
			panic(http.ErrAbortHandler)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)
	c.binary = buildTossctl(t, server.URL+"/v1/events")
	return c
}

func buildTossctl(t *testing.T, endpoint string) string {
	t.Helper()
	const module = "github.com/JungHoonGhae/tossinvest-cli/internal/"
	binary := filepath.Join(t.TempDir(), "tossctl.exe")
	out, err := exec.Command("go", "build", "-o", binary, "-ldflags",
		"-X "+module+"telemetry.Endpoint="+endpoint+" -X "+module+"version.Version=1.2.3", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return binary
}

// telemetryHome is an isolated config directory with the trading gates open and
// update checks off.
func telemetryHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := `{"schema_version":5,"trading":{"place":true,"allow_live_order_actions":true},"update_check":{"enabled":false}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func telemetryProcess(binary, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(binary, append([]string{"--config-dir", dir}, args...)...)
	// Everything except the loopback collector goes to a dead proxy, so the test
	// cannot reach a real service.
	cmd.Env = append([]string{
		"HOME=" + dir, "USERPROFILE=" + dir, "APPDATA=" + dir, "LOCALAPPDATA=" + dir,
		"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TOSSCTL_LANG=en", "TERM=xterm",
		"HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1",
	}, env...)
	return cmd
}

type processResult struct {
	stdout, stderr string
	code           int
	elapsed        time.Duration
}

func runTelemetry(t *testing.T, binary, dir string, env []string, args ...string) processResult {
	t.Helper()
	cmd := telemetryProcess(binary, dir, env, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	begin := time.Now()
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return processResult{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode(), time.Since(begin)}
}

func TestTelemetryProcess(t *testing.T) {
	t.Parallel()
	c := newCollector(t)
	accept := func(t *testing.T) string {
		t.Helper()
		dir := telemetryHome(t)
		if r := runTelemetry(t, c.binary, dir, nil, "telemetry", "on"); r.code != 0 || !strings.Contains(r.stdout, "telemetry: on") {
			t.Fatalf("telemetry on: %+v", r)
		}
		return dir
	}
	show := []string{"config", "show"}

	t.Run("nothing before consent", func(t *testing.T) {
		c.set("")
		dir := telemetryHome(t)
		for _, args := range [][]string{show, {"config", "show", "--output", "json"}, {"nope"}, {"telemetry", "status"}, {"telemetry", "preview"}} {
			r := runTelemetry(t, c.binary, dir, nil, args...)
			if strings.Contains(r.stdout+r.stderr, "Send anonymous") {
				t.Errorf("%v: asked without a terminal", args)
			}
		}
		c.none(t)
		if _, err := os.Stat(telemetry.ConsentPath(dir)); !os.IsNotExist(err) {
			t.Error("a non-interactive run must not record a choice")
		}
	})

	t.Run("off switches outrank consent", func(t *testing.T) {
		c.set("")
		dir := accept(t)
		for _, env := range []string{"DO_NOT_TRACK=1", telemetry.EnvDisable + "=1", "CI=true", telemetry.EnvPreview + "=1"} {
			runTelemetry(t, c.binary, dir, []string{env}, show...)
		}
		runTelemetry(t, c.binary, dir, nil, "telemetry", "off")
		runTelemetry(t, c.binary, dir, nil, show...)
		c.none(t)
	})

	t.Run("unparsed config dir sends nothing", func(t *testing.T) {
		c.set("")
		dir := accept(t)
		cmd := telemetryProcess(c.binary, dir, nil)
		cmd.Args = []string{c.binary, "--nope", "--config-dir", dir, "config", "show"}
		_ = cmd.Run()
		c.none(t)
	})

	t.Run("body carries no input", func(t *testing.T) {
		c.set("")
		dir := accept(t)
		env := []string{"TOSSCTL_OPENAPI_KEY=" + dummyToken, "TOSSCTL_OPENAPI_SECRET=" + dummyToken}
		runs := [][]string{
			{"quote", "get", dummySymbol},
			{"order", "place", "--symbol", dummySymbol, "--market", "us", "--side", "buy", "--type", "limit", "--qty", "7654321", "--price", "1234567", "--execute", "--confirm", dummyToken},
			{"quote", "get", "--" + dummyAccount},
			{"ops", "call", dummyToken},
		}
		for _, args := range runs {
			if r := runTelemetry(t, c.binary, dir, env, args...); r.code == 0 {
				t.Errorf("%v: expected a failure, got %+v", args, r)
			}
		}
		// An unknown command stops before --config-dir is parsed, so it is only
		// reported from the default directory.
		bare := func(args ...string) *exec.Cmd {
			cmd := telemetryProcess(c.binary, dir, append(env, "XDG_CONFIG_HOME="+dir))
			cmd.Args = append([]string{c.binary}, args...)
			return cmd
		}
		if out, err := bare("telemetry", "on").CombinedOutput(); err != nil {
			t.Fatalf("telemetry on: %v\n%s", err, out)
		}
		_ = bare(dummySymbol, dummyAccount).Run()
		allowed := map[string]bool{}
		for _, key := range []string{"schema", "version", "os", "arch", "surface", "command", "backend", "ok", "error", "http_status", "duration"} {
			allowed[key] = true
		}
		commands := map[string]string{}
		for _, body := range c.wait(t, len(runs)+1) {
			t.Log(body)
			for _, secret := range []string{dummyAccount, dummyToken, dummySymbol, "7654321", "1234567", dir, filepath.Base(dir)} {
				if strings.Contains(strings.ToLower(body), strings.ToLower(secret)) {
					t.Errorf("body leaks %q: %s", secret, body)
				}
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(body), &event); err != nil {
				t.Fatal(err)
			}
			for key := range event {
				if !allowed[key] {
					t.Errorf("field %q is not on the allow list", key)
				}
			}
			commands[event["command"].(string)] = event["error"].(string)
		}
		if commands["unknown"] != "usage" || commands["order place"] == "" || commands["ops call"] == "" {
			t.Errorf("unexpected events: %v", commands)
		}
	})

	t.Run("collector trouble changes nothing", func(t *testing.T) {
		dir := telemetryHome(t)
		commands := [][]string{show, {"config", "show", "--output", "json"}, {"quote", "get"}}
		var want []processResult
		for _, args := range commands {
			want = append(want, runTelemetry(t, c.binary, dir, nil, args...))
		}
		if err := telemetry.SaveChoice(dir, true); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"hang", "fail", "drop"} {
			c.set(mode)
			for i, args := range commands {
				got := runTelemetry(t, c.binary, dir, nil, args...)
				if got.stdout != want[i].stdout || got.stderr != want[i].stderr || got.code != want[i].code {
					t.Errorf("%s %v: got %+v, want %+v", mode, args, got, want[i])
				}
				// The sender gives up after 2s; the command must not wait for it.
				if got.elapsed > want[i].elapsed+time.Second {
					t.Errorf("%s %v: took %s, baseline %s", mode, args, got.elapsed, want[i].elapsed)
				}
			}
			c.wait(t, len(commands))
			time.Sleep(100 * time.Millisecond)
			if got := c.received(); len(got) != len(commands) {
				t.Errorf("%s: %d requests for %d commands; failures must not be retried", mode, len(got), len(commands))
			}
		}
	})

	t.Run("mcp", func(t *testing.T) {
		c.set("hang")
		dir := accept(t)
		cmd := telemetryProcess(c.binary, dir, nil, "mcp")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		replies := json.NewDecoder(stdout)
		call := func(operation, params string) {
			t.Helper()
			begin := time.Now()
			if _, err := io.WriteString(stdin, callOperation(operation, params)+"\n"); err != nil {
				t.Fatal(err)
			}
			var reply map[string]any
			if err := replies.Decode(&reply); err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(begin); waited > time.Second {
				t.Errorf("%s waited %s for the collector", operation, waited)
			}
		}
		call("auth_status", "")
		call("get_quote_"+dummySymbol, `"symbol":"`+dummySymbol+`"`) // unknown id: not reported
		got := c.wait(t, 1)
		if len(got) != 1 || !strings.Contains(got[0], `"surface":"mcp","command":"auth_status"`) || !strings.Contains(got[0], `"ok":true`) {
			t.Errorf("unexpected events: %q", got)
		}
		runTelemetry(t, c.binary, dir, nil, "telemetry", "off")
		call("auth_status", "")
		stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if got := c.received(); len(got) != 1 {
			t.Errorf("a running server must notice `telemetry off`: %q", got)
		}
	})
}

func TestTelemetryWithoutCollector(t *testing.T) {
	t.Parallel()
	binary := buildTossctl(t, "")
	dir := telemetryHome(t)
	if r := runTelemetry(t, binary, dir, nil, "telemetry", "status", "--output", "json"); !strings.Contains(r.stdout, `"no_collector"`) {
		t.Errorf("status: %+v", r)
	}
	if r := runTelemetry(t, binary, dir, nil, "telemetry", "on"); r.code == 0 {
		t.Error("turning on a build without a collector must fail")
	}
	if _, err := os.Stat(telemetry.ConsentPath(dir)); !os.IsNotExist(err) {
		t.Error("a build without a collector must not store consent")
	}
}
