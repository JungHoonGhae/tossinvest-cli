package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/monitor"
)

// TestMonitorShapeEndToEnd runs the real binary against made-up responses.
// Only quote-trades answers; every other probe fails on 404, so the exit code
// stays 1 and the checks below look at what is reported.
func TestMonitorShapeEndToEnd(t *testing.T) {
	var body atomic.Value
	body.Store(`{"result":[{"price":41999,"volume":3}]}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/stock-prices/A005930/ticks" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"provider":"test","cookies":{"SESSION":"dummy"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		cmd := cliProcess(t, server.URL, "", append([]string{"--config-dir", dir, "monitor", "api"}, args...)...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		return stdout.String(), stderr.String()
	}

	if out, errOut := run(); !strings.Contains(out, "--save-baseline") {
		t.Fatalf("no hint about a missing baseline:\n%s\n%s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, monitor.BaselineFile)); !os.IsNotExist(err) {
		t.Fatalf("a plain run wrote a baseline: %v", err)
	}
	good := body.Swap(`{"error":"down"}`)
	if out, _ := run("--save-baseline"); !strings.Contains(out, "Nothing was saved") {
		t.Fatalf("a save with no passing probe is not reported:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, monitor.BaselineFile)); !os.IsNotExist(err) {
		t.Fatalf("a failed run wrote a baseline: %v", err)
	}
	body.Store(good)
	if out, errOut := run("--save-baseline"); !strings.Contains(out, "1 response shape") {
		t.Fatalf("save not reported:\n%s\n%s", out, errOut)
	}

	body.Store(`{"result":[{"price":"41999"}]}`)
	out, _ := run("--output", "json")
	var report monitorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	var trades monitorProbeReport
	for _, p := range report.Probes {
		if p.Name == "quote-trades" {
			trades = p
		}
	}
	if report.OK || report.ShapesCompared != 1 || trades.OK || len(trades.Changes) != 2 || report.Next == "" {
		t.Errorf("report = ok:%t compared:%d next:%q probe:%+v", report.OK, report.ShapesCompared, report.Next, trades)
	}
	if strings.Contains(out, "41999") {
		t.Errorf("output holds a response value:\n%s", out)
	}

	// An accepted change is learned and stops being reported.
	run("--save-baseline")
	if out, _ := run("--output", "json"); strings.Contains(out, `"changes"`) {
		t.Errorf("accepted shape still reported:\n%s", out)
	}
}

func TestApplyShapeChangesFailsOnlyOnClearChanges(t *testing.T) {
	results := []monitor.Result{
		{Probe: monitor.Probe{Name: "a"}, OK: true, Changes: []monitor.Change{{Path: "result.items", Kind: "empty", Level: monitor.LevelReview}}},
		{Probe: monitor.Probe{Name: "b"}, OK: true, Changes: []monitor.Change{{Path: "result.total", Kind: "missing", Level: monitor.LevelChanged}}},
	}
	failOnShapeChanges(results)
	if !results[0].OK || results[1].OK {
		t.Errorf("OK = %t, %t; want true, false", results[0].OK, results[1].OK)
	}

	var stdout, stderr bytes.Buffer
	printResults(&stdout, &stderr, results, false)
	printShapeSummary(&stdout, results, 2)
	for _, want := range []string{"result.items", "result.total", "to check: 1"} {
		if !strings.Contains(stdout.String()+stderr.String(), want) {
			t.Errorf("missing %q:\n%s%s", want, stdout.String(), stderr.String())
		}
	}
	if strings.Contains(stderr.String(), "result.items") {
		t.Error("an uncertain change must not look like a failure")
	}
}
