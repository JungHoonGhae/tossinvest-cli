package telemetry

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func sample() Event {
	return New("1.2.3", CLI, "quote get", BackendWTS, ErrServerStatus, 503, 1500*time.Millisecond)
}

func withEndpoint(t *testing.T, endpoint string) {
	t.Helper()
	previous := Endpoint
	Endpoint = endpoint
	t.Cleanup(func() { Endpoint = previous })
}

func TestBodyHasOnlyPublishedFields(t *testing.T) {
	body, err := sample().Encode()
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../schemas/telemetry.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		AdditionalProperties bool `json:"additionalProperties"`
		Properties           map[string]struct {
			Enum []any `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.AdditionalProperties {
		t.Error("the published schema must refuse unknown fields")
	}
	for key := range sent {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("field %q is sent but not published", key)
		}
	}
	if len(sent) != len(schema.Properties) {
		t.Errorf("sent %d fields, schema publishes %d", len(sent), len(schema.Properties))
	}
	for field, want := range map[string]any{
		"error": errorValues, "backend": backendValues, "duration": durationValues,
		"os": osValues, "arch": archValues, "surface": []Surface{CLI, MCP},
	} {
		data, _ := json.Marshal(want)
		var values []any
		_ = json.Unmarshal(data, &values)
		if !reflect.DeepEqual(values, schema.Properties[field].Enum) {
			t.Errorf("%s: code allows %v, schema publishes %v", field, values, schema.Properties[field].Enum)
		}
	}
}

func TestValidateRejectsFreeText(t *testing.T) {
	for name, change := range map[string]func(*Event){
		"version":     func(e *Event) { e.Version = "1.2.3-junghoon" },
		"os":          func(e *Event) { e.OS = "my-host" },
		"arch":        func(e *Event) { e.Arch = "x" },
		"surface":     func(e *Event) { e.Surface = "x" },
		"command":     func(e *Event) { e.Command = "order place --symbol AAPL" },
		"path":        func(e *Event) { e.Command = "/Users/someone" },
		"long":        func(e *Event) { e.Command = strings.Repeat("a", 65) },
		"backend":     func(e *Event) { e.Backend = "https://example.invalid" },
		"error":       func(e *Event) { e.Error = "account 999-99-999999" },
		"status":      func(e *Event) { e.HTTPStatus = 99999999 },
		"duration":    func(e *Event) { e.Duration = "1534ms" },
		"ok mismatch": func(e *Event) { e.OK = true },
	} {
		e := sample()
		change(&e)
		if _, err := e.Encode(); err == nil {
			t.Errorf("%s: %+v must be refused", name, e)
		}
	}
	if got := New("0.5.0-junghoon-pc", CLI, "version", BackendLocal, "", 0, 0).Version; got != "other" {
		t.Errorf("custom build version leaked: %q", got)
	}
}

func TestSenderRefusesUnknownFields(t *testing.T) {
	body, _ := sample().Encode()
	if _, err := decode(strings.NewReader(string(body))); err != nil {
		t.Fatalf("valid event refused: %v", err)
	}
	extra := strings.Replace(string(body), "{", `{"account":"999-99-999999",`, 1)
	if _, err := decode(strings.NewReader(extra)); err == nil {
		t.Error("unknown field accepted")
	}
	if _, err := decode(strings.NewReader(strings.Repeat(" ", maxEventBytes) + string(body))); err == nil {
		t.Error("oversized body accepted")
	}
}

func TestResolvePrecedence(t *testing.T) {
	withEndpoint(t, "https://collector.invalid/v1")
	dir := t.TempDir()
	env := func(pairs ...string) func(string) string {
		return func(name string) string {
			if i := slices.Index(pairs, name); i >= 0 {
				return pairs[i+1]
			}
			return ""
		}
	}
	check := func(label string, getenv func(string) string, want State) {
		t.Helper()
		if got := Resolve(dir, getenv); got != want {
			t.Errorf("%s: got %+v, want %+v", label, got, want)
		}
	}
	check("fresh", env(), State{Reason: ReasonNotAsked})
	if err := SaveChoice(dir, true); err != nil {
		t.Fatal(err)
	}
	check("accepted", env(), State{Enabled: true, Reason: ReasonAccepted})
	check("DO_NOT_TRACK", env("DO_NOT_TRACK", "1"), State{Reason: ReasonDoNotTrack})
	check("DO_NOT_TRACK=0", env("DO_NOT_TRACK", "0"), State{Enabled: true, Reason: ReasonAccepted})
	check("own variable", env(EnvDisable, "1"), State{Reason: ReasonEnv})
	check("CI", env("CI", "true"), State{Reason: ReasonCI})

	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(ConsentPath(dir), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"enabled":true,"consent_version":0}`)
	check("outdated yes", env(), State{Reason: ReasonNotAsked})
	write(`{"enabled":false,"consent_version":0}`)
	check("outdated no", env(), State{Reason: ReasonDeclined})
	write(`broken`)
	check("broken file", env(), State{Reason: ReasonUnreadable})

	if err := SaveChoice(dir, true); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"", "http://collector.example/v1", "http://localhost.example", "ftp://127.0.0.1", "https://user:pw@collector.example"} {
		Endpoint = endpoint
		check("endpoint "+endpoint, env(), State{Reason: ReasonNoCollector})
	}
}

func TestSenderEnvironmentDropsSecrets(t *testing.T) {
	env := senderEnv(func(name string) (string, bool) { return "x", true })
	for _, pair := range env {
		if strings.HasPrefix(pair, "TOSS") {
			t.Errorf("passed on %q", pair)
		}
	}
	if len(env) == 0 {
		t.Error("proxy settings must be passed on")
	}
}
