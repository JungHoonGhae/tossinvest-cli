package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMainPrintsErrorOnce re-executes the test binary as tossctl, because the
// duplicate came from main() itself printing what cobra had already printed.
func TestMainPrintsErrorOnce(t *testing.T) {
	if os.Getenv("TOSSCTL_TEST_RUN_MAIN") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{"tossctl"}, os.Args[i+1:]...)
				break
			}
		}
		main()
		os.Exit(0)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"unknown flag":    {[]string{"version", "--quantity"}, "unknown flag: --quantity"},
		"unknown command": {[]string{"nope"}, `unknown command "nope" for "tossctl"`},
		"command error":   {[]string{"version", "--output", "xml"}, "xml"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			args := append([]string{"-test.run=^TestMainPrintsErrorOnce$", "--"}, tc.args...)
			cmd := exec.Command(os.Args[0], append(args, "--config-dir", home)...)
			cmd.Env = append(os.Environ(), "TOSSCTL_TEST_RUN_MAIN=1", "HOME="+home, "XDG_CONFIG_HOME="+home, "XDG_CACHE_HOME="+home)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr

			var exit *exec.ExitError
			if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("expected exit code 1, got %v\nstderr: %s", err, stderr.String())
			}
			if got := strings.Count(stderr.String(), tc.want); got != 1 {
				t.Errorf("expected %q once, got %d times:\n%s", tc.want, got, stderr.String())
			}
			if !strings.HasPrefix(stderr.String(), "Error: ") {
				t.Errorf("expected the Error: prefix, got:\n%s", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("errors must not reach stdout, got:\n%s", stdout.String())
			}
		})
	}
}
