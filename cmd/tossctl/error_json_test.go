package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/auth"
	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/monitor"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/spf13/cobra"
)

func parsedCommand(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd, rest, err := newRootCmd().Find(args)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.ParseFlags(rest); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// failures has at least one example per published code.
var failures = []struct {
	err       error
	code      telemetry.Error
	status    int
	retryRead bool
	orderCode telemetry.Error // when an order command fails this way
}{
	{invalidInputf("bad value"), telemetry.ErrUsage, 0, false, telemetry.ErrUsage},
	{context.Canceled, telemetry.ErrCanceled, 0, false, telemetry.ErrOrderUnconfirmed},
	{context.DeadlineExceeded, telemetry.ErrTimeout, 0, true, telemetry.ErrOrderUnconfirmed},
	{fmt.Errorf("%w: refused", official.ErrTransport), telemetry.ErrNetwork, 0, true, telemetry.ErrOrderUnconfirmed},
	{userFacingCommandError(session.ErrNoSession), telemetry.ErrNoSession, 0, false, telemetry.ErrNoSession},
	{userFacingCommandError(&tossclient.AuthError{StatusCode: 401}), telemetry.ErrAuthRejected, 401, false, telemetry.ErrAuthRejected},
	{hybrid.ErrOfficialAccessRequired, telemetry.ErrOfficialRequired, 0, false, telemetry.ErrOfficialRequired},
	{official.ErrIPNotAllowed, telemetry.ErrIPNotAllowed, 0, false, telemetry.ErrIPNotAllowed},
	{official.ErrAccountAmbiguous, telemetry.ErrAccountAmbiguous, 0, false, telemetry.ErrAccountAmbiguous},
	{fmt.Errorf("the request was not sent: %w", official.ErrAccountChanged), telemetry.ErrAccountAmbiguous, 0, false, telemetry.ErrAccountAmbiguous},
	{official.ErrRateLimited, telemetry.ErrRateLimited, 429, true, telemetry.ErrRateLimited},
	{&official.APIError{Code: 404}, telemetry.ErrClientStatus, 404, false, telemetry.ErrClientStatus},
	{&tossclient.StatusError{StatusCode: 503}, telemetry.ErrServerStatus, 503, true, telemetry.ErrOrderUnconfirmed},
	{&tossclient.StatusError{StatusCode: 302}, telemetry.ErrUnexpectedStatus, 302, false, telemetry.ErrOrderUnconfirmed},
	{json.Unmarshal([]byte("<html>"), &struct{}{}), telemetry.ErrDecode, 0, false, telemetry.ErrOrderUnconfirmed},
	{userFacingTradingError(config.Paths{}, trading.ErrConfirmMismatch), telemetry.ErrTradingGate, 0, false, telemetry.ErrTradingGate},
	{fmt.Errorf("%w (status FINISHED)", trading.ErrStrategyEnded), telemetry.ErrTradingGate, 0, false, telemetry.ErrTradingGate},
	{fmt.Errorf("%w: dummy", official.ErrOrderBlocked), telemetry.ErrBrokerRejected, 403, false, telemetry.ErrBrokerRejected},
	{trading.ErrInteractiveAuthRequired, telemetry.ErrBrokerAction, 0, false, telemetry.ErrBrokerAction},
	{&trading.PrepareRejectedError{StatusCode: 422}, telemetry.ErrBrokerRejected, 422, false, telemetry.ErrBrokerRejected},
	{&trading.OutcomeUnknownError{Action: "place", Err: context.DeadlineExceeded}, telemetry.ErrOrderUnconfirmed, 0, false, telemetry.ErrOrderUnconfirmed},
	{errors.New("something else"), telemetry.ErrOther, 0, false, telemetry.ErrOther},
}

// notSubmitted are the codes that prove no order is waiting at the broker.
var notSubmitted = map[telemetry.Error]bool{
	telemetry.ErrUsage: true, telemetry.ErrTradingGate: true, telemetry.ErrNoSession: true,
	telemetry.ErrOfficialRequired: true, telemetry.ErrAccountAmbiguous: true, telemetry.ErrBrokerRejected: true,
}

func TestDescribeFailure(t *testing.T) {
	read := parsedCommand(t, "quote", "get", "AAPL")
	orders := map[string]*cobra.Command{
		"place":       parsedCommand(t, "order", "place", "--symbol", "AAPL", "--side", "buy"),
		"cancel":      parsedCommand(t, "order", "cancel"),
		"amend":       parsedCommand(t, "order", "amend"),
		"conditional": parsedCommand(t, "order", "conditional", "cancel", "1"),
		"ops":         parsedCommand(t, "ops", "call", "place_order"),
		"strategy":    parsedCommand(t, "strategy", "delete", "strat-1", "--execute"),
		"opsStrategy": parsedCommand(t, "ops", "call", "delete_strategy"),
	}
	for _, tc := range failures {
		got := describeFailure(read, tc.err, true)
		if got.Code != tc.code || got.HTTPStatus != tc.status || got.Retryable != tc.retryRead || got.Message == "" || got.Next == "" {
			t.Errorf("read %s: got %+v", tc.code, got)
		}
		for name, cmd := range orders {
			got := describeFailure(cmd, tc.err, true)
			if got.Code != tc.orderCode || got.HTTPStatus != tc.status {
				t.Errorf("%s %s: got %+v", name, tc.code, got)
			}
			if got.Retryable {
				t.Errorf("%s %s: an order must never be marked retryable", name, tc.code)
			}
			check := "tossctl orders list"
			if strings.HasSuffix(strings.ToLower(name), "strategy") {
				check = "First check `tossctl strategy show"
			}
			if !notSubmitted[got.Code] && !strings.Contains(got.Next, check) {
				t.Errorf("%s %s: must point at %q first: %q", name, tc.code, check, got.Next)
			}
		}
	}
}

func TestDescribeFailureByCommand(t *testing.T) {
	timeout := context.DeadlineExceeded
	for _, tc := range []struct {
		args      []string
		err       error
		retryable bool
		next      string
	}{
		{[]string{"ops", "call", "accounts"}, timeout, true, ""},
		{[]string{"ops", "call", "no_such_operation"}, timeout, false, "tossctl orders list"},
		{[]string{"history", "sync"}, timeout, false, "Read the current state back"},
		{[]string{"paper", "order", "place"}, timeout, false, "Read the current state back"},
		{[]string{"auth", "extend"}, auth.ErrExtensionTimeout, false, "Ask the user"}, // each attempt pushes to the phone
		{[]string{"config", "show"}, timeout, false, ""},
	} {
		got := describeFailure(parsedCommand(t, tc.args...), tc.err, true)
		if got.Retryable != tc.retryable || !strings.Contains(got.Next, tc.next) {
			t.Errorf("%v: got %+v", tc.args, got)
		}
	}
	// Refused before anything was sent: the way on is a new preview, not the order history.
	changed := userFacingTradingError(config.Paths{}, fmt.Errorf("the request was not sent: %w", official.ErrAccountChanged))
	for _, args := range [][]string{{"order", "place", "--symbol", "AAPL", "--side", "buy"}, {"order", "conditional", "cancel", "1"}, {"ops", "call", "place_order"}} {
		got := describeFailure(parsedCommand(t, args...), changed, true)
		if got.Code != telemetry.ErrAccountAmbiguous || got.Retryable || strings.Contains(got.Next, "orders list") ||
			!strings.Contains(got.Next, "account") || !strings.Contains(got.Next, "new preview") {
			t.Errorf("%v: got %+v", args, got)
		}
	}
	// Nothing ran, whatever the command could have done.
	if got := describeFailure(parsedCommand(t, "order", "place"), errors.New("unknown flag: --x"), false); got.Code != telemetry.ErrUsage {
		t.Errorf("not started: got %+v", got)
	}
}

// Operations refused before a request keep their text and gain a category.
func TestOperationRefusalsAreClassified(t *testing.T) {
	catalog := ops.NewCatalog()
	for _, tc := range []struct {
		id   string
		args map[string]any
		want telemetry.Error
	}{
		{"nope", nil, telemetry.ErrUsage},
		{"accounts", map[string]any{"bogus": 1}, telemetry.ErrUsage},
		{"accounts", nil, telemetry.ErrOfficialRequired},
		{"watchlist", nil, telemetry.ErrNoSession},
	} {
		_, err := catalog.Call(context.Background(), &ops.Deps{}, tc.id, tc.args)
		if err == nil {
			t.Fatalf("%s: expected an error", tc.id)
		}
		if code, _ := classifyFailure(err); code != tc.want {
			t.Errorf("%s: got %s, want %s (%v)", tc.id, code, tc.want, err)
		}
	}
}

func TestProbeFailure(t *testing.T) {
	cmd := parsedCommand(t, "monitor", "api")
	got := describeFailure(cmd, probeFailure([]monitor.Result{{OK: true}, {Status: 500}, {Skipped: true}}), true)
	if got.Code != telemetry.ErrOther || got.Message != "1 of 3 API probes failed" {
		t.Errorf("got %+v", got)
	}
	if got := describeFailure(cmd, probeFailure([]monitor.Result{{Status: 500}, {Status: 401}}), true); got.Code != telemetry.ErrAuthRejected {
		t.Errorf("got %+v", got)
	}
}

// Every value below is synthetic.
func TestErrorMessageHidesIdentifiers(t *testing.T) {
	const (
		email  = "nobody@example.invalid"
		cookie = "ck-91af"
		long   = "Zx9Zx9Zx9Zx9Zx9Zx9Zx9Zx9Zx9"
	)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	body := `{"error":{"code":"invalid-request","message":"account ` + dummyAccount + ` of ` + email + `"},"holder":"Synthetic Holder","accessToken":"` + dummyToken + `"}`
	for name, err := range map[string]error{
		"official body": fmt.Errorf("placing: %w", &official.APIError{Code: 400, Body: body}),
		"wts body":      &tossclient.StatusError{StatusCode: 400, Endpoint: "/api/v1/x?accountKey=" + cookie, Body: body},
		"broker":        userFacingPlaceError(config.Paths{}, &trading.PrepareRejectedError{BrokerMessage: "계좌 " + dummyAccount + " " + email}, nil),
		"header":        errors.New("Cookie: SESSION=" + cookie + "; UTK=" + cookie),
		"bearer":        errors.New("Authorization: Bearer " + cookie),
		"query":         errors.New(`Get "https://example.invalid/a?access_token=` + cookie + `&n=1": refused`),
		"json":          errors.New(`{"refreshToken": "` + cookie + `"}`),
		"typed flag":    errors.New("unknown flag: --" + dummyAccount),
		"typed command": fmt.Errorf("unknown command %q for %q", email, "tossctl"),
		"long token":    errors.New("rejected " + long),
		"home":          errors.New("open " + home + "/config.json: denied"),
	} {
		var out bytes.Buffer
		writeJSONError(&out, describeFailure(parsedCommand(t, "quote", "get", "AAPL"), err, true))
		for _, secret := range []string{dummyAccount, dummyToken, email, cookie, long, "Synthetic Holder", home} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s leaks %q: %s", name, secret, out.String())
			}
		}
	}

	for _, keep := range []string{
		"live order actions are disabled; set `trading.allow_live_order_actions=true` in config.json",
		"unexpected status 503 for /api/v2/wts/trading/order/prepare",
		`Post "https://example.invalid/oauth2/token": dial tcp: refused`,
		"expire date 2026-01-02 must not be in the past",
	} {
		if got := errorMessage(errors.New(keep)); got != keep {
			t.Errorf("useful text was masked: %q", got)
		}
	}
}

type processError struct {
	stdout, stderr string
	code           int
}

func runProcess(t *testing.T, backend string, env []string, args ...string) processError {
	t.Helper()
	cmd := cliProcess(t, backend, "", args...)
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	return processError{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

// The whole program, against a fake Toss server: off by default with the exact
// text it always printed, one JSON object when asked for.
func TestJSONErrorsProcess(t *testing.T) {
	orders := 0
	toss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
		case "GET /api/v1/accounts":
			_, _ = io.WriteString(w, `{"result":[{"accountNo":"000-00","accountSeq":7,"accountType":"BROKERAGE"}]}`)
		case "POST /api/v1/orders":
			orders++
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer toss.Close()

	on := []string{errorFormatEnv + "=json"}
	order := []string{"--symbol", "AAPL", "--market", "us", "--side", "buy", "--type", "limit", "--qty", "1", "--price", "100", "--currency-mode", "USD"}
	preview := runProcess(t, toss.URL, on, append([]string{"order", "preview", "--output", "json"}, order...)...)
	match := regexp.MustCompile(`"confirm_token": "([^"]+)"`).FindStringSubmatch(preview.stdout)
	if match == nil || preview.stderr != "" || preview.code != 0 {
		t.Fatalf("a successful command must stay as it is: %+v", preview)
	}

	for name, tc := range map[string]struct {
		args      []string
		plain     string // exact stderr without the variable
		code      telemetry.Error
		retryable bool
	}{
		"unknown command": {[]string{"xyzzy"}, "Error: unknown command \"xyzzy\" for \"tossctl\"\nRun 'tossctl --help' for usage.\n", telemetry.ErrUsage, false},
		"unknown flag":    {[]string{"quote", "get", "--nope"}, "Error: unknown flag: --nope\n", telemetry.ErrUsage, false},
		"missing argument": {[]string{"ops", "describe"}, "Error: accepts 1 arg(s), received 0\n",
			telemetry.ErrUsage, false},
		"bad format": {[]string{"version", "--output", "xml"}, "Error: unsupported output format \"xml\"; expected one of: table, json, csv\n",
			telemetry.ErrUsage, false},
		"bad order value": {[]string{"order", "preview", "--symbol", "AAPL", "--side", "buy", "--qty", "0", "--price", "1"},
			"Error: quantity must be greater than zero\n", telemetry.ErrUsage, false},
		"no execute flag": {append([]string{"order", "place"}, order...),
			"Error: live trading is blocked by default; rerun with `--execute` after reviewing `tossctl order preview`\n", telemetry.ErrTradingGate, false},
		"order answered 503": {append([]string{"order", "place", "--execute", "--confirm", match[1]}, order...),
			"Error: 공식 경로 주문 실패 — 중복 주문 방지를 위해 웹 세션으로 자동 재시도하지 않습니다. `tossctl orders official` (미체결)과 `tossctl orders official --status CLOSED` (종료)로 접수 여부를 확인한 뒤 다시 시도하세요: official: server error\n", telemetry.ErrOrderUnconfirmed, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, env := range [][]string{nil, {errorFormatEnv + "="}, {errorFormatEnv + "=text"}} {
				if got := runProcess(t, toss.URL, env, tc.args...); got != (processError{"", tc.plain, 1}) {
					t.Errorf("%v: got %+v", env, got)
				}
			}
			got := runProcess(t, toss.URL, on, tc.args...)
			t.Logf("%s", got.stderr)
			var reply struct {
				Error *errorReport `json:"error"`
			}
			dec := json.NewDecoder(strings.NewReader(got.stderr))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&reply); err != nil || reply.Error == nil {
				t.Fatalf("stderr is not one JSON error: %v\n%s", err, got.stderr)
			}
			if got.stdout != "" || got.code != 1 || strings.Count(got.stderr, "\n") != 1 {
				t.Errorf("want one stderr line and exit code 1, got %+v", got)
			}
			if reply.Error.Code != tc.code || reply.Error.Retryable != tc.retryable {
				t.Errorf("got %+v", *reply.Error)
			}
		})
	}
	if orders != 4 {
		t.Errorf("4 order runs sent %d requests; a failed order must not be resent", orders)
	}
}

// Agents rely on the published list, so every code must be in it.
func TestErrorCodesAreDocumented(t *testing.T) {
	for _, file := range []string{
		"../../skills/tossctl/SKILL.md",
		"../../website-fumadocs/content/docs/guide/agents.mdx",
		"../../website-fumadocs/content/docs/guide/agents.en.mdx",
	} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range failures {
			if !strings.Contains(string(body), "`"+string(tc.code)+"`") {
				t.Errorf("%s does not list %s", file, tc.code)
			}
		}
	}
}

// Renewing the key does not lift an order block, and the block may be deliberate.
func TestOrderBlockedIsNotAnAuthProblem(t *testing.T) {
	blocked := userFacingTradingError(config.Paths{}, fmt.Errorf("%w: dummy", official.ErrOrderBlocked))
	cmd := describeFailure(parsedCommand(t, "order", "place", "--symbol", "AAPL", "--side", "buy"), blocked, true)
	op, _ := ops.NewCatalog().Get("place_order")
	for _, got := range []errorReport{cmd, describeOperationFailure(&op, map[string]any{"execute": true}, blocked)} {
		if got.Retryable || !strings.Contains(got.Next, "order block") {
			t.Errorf("got %+v", got)
		}
		for _, wrong := range []string{"renew", "reissue", "openapi login", "auth login", "allowed IP", "IP list"} {
			if strings.Contains(got.Message+got.Next, wrong) {
				t.Errorf("an order block must not suggest %q: %+v", wrong, got)
			}
		}
	}
}
