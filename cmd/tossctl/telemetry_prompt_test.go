//go:build !windows

package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/charmbracelet/x/xpty"
)

// runInTerminal runs tossctl on a pseudo-terminal and types keys once the
// question appears. asked reports whether it did.
func runInTerminal(t *testing.T, binary, dir, keys string, env []string, args ...string) (screen string, asked bool, code int) {
	t.Helper()
	pty, err := xpty.NewUnixPty(100, 50)
	if err != nil {
		t.Skipf("PTY unavailable: %v", err)
	}
	defer pty.Close()
	cmd := telemetryProcess(binary, dir, env, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pty.Slave(), pty.Slave(), pty.Slave()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	output := make(chan string, 64)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := pty.Master().Read(buf)
			if n > 0 {
				output <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	for {
		select {
		case chunk := <-output:
			screen += chunk
			if !asked && strings.Contains(screen, "Send anonymous usage reports?") {
				asked = true
				time.Sleep(100 * time.Millisecond)
				_, _ = io.WriteString(pty.Master(), keys)
			}
		case <-exited:
			for {
				select {
				case chunk := <-output:
					screen += chunk
				case <-time.After(100 * time.Millisecond):
					return screen, asked, cmd.ProcessState.ExitCode()
				}
			}
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("no exit; screen:\n%s", screen)
		}
	}
}

func TestTelemetryQuestion(t *testing.T) {
	t.Parallel()
	c := newCollector(t)

	for name, tc := range map[string]struct {
		keys    string
		enabled bool
	}{
		"enter means no":  {"\r", false},
		"ctrl-c means no": {"\x03", false},
		"yes":             {"y", true},
	} {
		t.Run(name, func(t *testing.T) {
			c.set("")
			dir := telemetryHome(t)
			screen, asked, code := runInTerminal(t, c.binary, dir, tc.keys, nil, "config", "show")
			if !asked || code != 0 {
				t.Fatalf("asked=%v code=%d\n%s", asked, code, screen)
			}
			for _, want := range []string{`"command": "config show"`, "account numbers", "telemetry off"} {
				if !strings.Contains(screen, want) {
					t.Errorf("the question must show %q:\n%s", want, screen)
				}
			}
			state := telemetry.State{}
			data, err := os.ReadFile(telemetry.ConsentPath(dir))
			if err != nil {
				t.Fatal(err)
			}
			state.Enabled = strings.Contains(string(data), `"enabled":true`)
			if state.Enabled != tc.enabled {
				t.Errorf("stored %s", data)
			}
			c.none(t) // not even the command that asked is reported
			if _, again, _ := runInTerminal(t, c.binary, dir, "", nil, "config", "show"); again {
				t.Error("asked twice")
			}
			if tc.enabled {
				c.wait(t, 1)
			}
		})
	}

	t.Run("never asked", func(t *testing.T) {
		c.set("")
		for name, tc := range map[string]struct {
			env  []string
			args []string
		}{
			"json":         {nil, []string{"config", "show", "--output", "json"}},
			"CI":           {[]string{"CI=1"}, []string{"config", "show"}},
			"do not track": {[]string{"DO_NOT_TRACK=1"}, []string{"config", "show"}},
			"failed":       {nil, []string{"quote", "get"}},
			"help":         {nil, []string{"--help"}},
			"order":        {nil, []string{"order", "preview", "--symbol", "AAPL", "--market", "us", "--side", "buy", "--type", "limit", "--qty", "1", "--price", "1"}},
			"state change": {nil, []string{"config", "experimental", "paper-trading", "--disable"}},
		} {
			dir := telemetryHome(t)
			if screen, asked, _ := runInTerminal(t, c.binary, dir, "\r", tc.env, tc.args...); asked {
				t.Errorf("%s: asked\n%s", name, screen)
			}
			if _, err := os.Stat(telemetry.ConsentPath(dir)); !os.IsNotExist(err) {
				t.Errorf("%s: recorded a choice", name)
			}
		}
		c.none(t)
	})

	t.Run("no collector", func(t *testing.T) {
		if _, asked, _ := runInTerminal(t, buildTossctl(t, ""), telemetryHome(t), "\r", nil, "config", "show"); asked {
			t.Error("a build without a collector must not ask")
		}
	})
}
