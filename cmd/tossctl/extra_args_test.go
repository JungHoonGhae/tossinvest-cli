package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/spf13/cobra"
)

// The usage line is what a user reads, so it decides who may take arguments. A
// new command that takes one must say so there and declare Args.
func TestOnlyDocumentedArgumentsAreAccepted(t *testing.T) {
	checked := 0
	for _, cmd := range leafCommands(newRootCmd()) {
		if cmd.HasSubCommands() {
			continue // see TestUnknownSubcommandInEveryGroup
		}
		checked++
		if cmd.Args == nil {
			t.Errorf("%s ignores extra arguments", cmd.CommandPath())
			continue
		}
		_, usage, _ := strings.Cut(cmd.Use, " ")
		if usage == "" {
			if err := cmd.Args(cmd, []string{"zzzz"}); err == nil {
				t.Errorf("%s ignores an extra argument", cmd.CommandPath())
			} else if code, _ := classifyCommandFailure(cmd, err, false); code != telemetry.ErrUsage {
				t.Errorf("%s: classified as %s", cmd.CommandPath(), code)
			}
		} else if cmd.Args(cmd, []string{"zzzz"}) != nil && cmd.Args(cmd, []string{"zzzz", "zzzz"}) != nil {
			t.Errorf("%s documents %q but refuses it", cmd.CommandPath(), usage)
		}
	}
	if checked < 100 {
		t.Errorf("walked only %d commands", checked)
	}
}

func TestRejectExtraArgsKeepsDeclaredArgs(t *testing.T) {
	declared := errors.New("declared")
	run := func(*cobra.Command, []string) {}
	root, group := &cobra.Command{Use: "r"}, &cobra.Command{Use: "g", Run: run}
	own := &cobra.Command{Use: "own <x>", Run: run, Args: func(*cobra.Command, []string) error { return declared }}
	plain := &cobra.Command{Use: "plain", Run: run}
	root.AddCommand(group)
	group.AddCommand(own, plain)
	rejectExtraArgs(root)
	if own.Args(own, nil) != declared || plain.Args == nil || group.Args != nil {
		t.Error("only a leaf without its own rule may be changed")
	}
}

func TestExtraArgsProcess(t *testing.T) {
	const dead = "http://127.0.0.1:1"
	for _, args := range [][]string{
		{"version", "zzzz"},
		{"portfolio", "positions", "zzzz", "--output", "json"},
		{"order", "place", "--symbol", "AAPL", "--side", "buy", "--qty", "1", "--price", "1", "--execute", "zzzz"},
	} {
		path := args[0]
		if path != "version" {
			path += " " + args[1]
		}
		plain := "Error: unknown command \"zzzz\" for \"tossctl " + path + "\"\n"
		if got := runProcess(t, dead, nil, args...); got != (processError{"", plain, 1}) {
			t.Errorf("%v: got %+v", args, got)
		}
		got := runProcess(t, dead, []string{errorFormatEnv + "=json"}, args...)
		var reply struct {
			Error errorReport `json:"error"`
		}
		if err := json.Unmarshal([]byte(got.stderr), &reply); err != nil || got.stdout != "" || got.code != 1 ||
			reply.Error.Code != telemetry.ErrUsage || reply.Error.Retryable {
			t.Errorf("%v: got %+v (%v)", args, got, err)
		}
		got = runProcess(t, dead, []string{telemetry.EnvPreview + "=1"}, args...)
		if !strings.Contains(got.stderr, `"command":"`+path+`"`) || !strings.Contains(got.stderr, `"error":"usage"`) || strings.Count(got.stderr, "zzzz") != 1 {
			t.Errorf("%v: telemetry %q", args, got.stderr)
		}
	}
}
