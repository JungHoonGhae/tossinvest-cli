package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
)

func TestUnknownSubcommandInEveryGroup(t *testing.T) {
	var contract any
	body, err := os.ReadFile("../../website-fumadocs/lib/telemetry-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &contract); err != nil {
		t.Fatal(err)
	}

	tree := newRootCmd()
	tree.InitDefaultCompletionCmd()
	groups := 0
	for _, group := range allCommands(tree) {
		if !group.HasParent() || !group.HasSubCommands() {
			continue
		}
		if group.Runnable() && group.Args != nil {
			if group.CommandPath() != "tossctl market earnings" { // takes an event id and checks it
				t.Errorf("%s takes its own arguments; make sure a mistyped subcommand fails", group.CommandPath())
			}
			continue
		}
		groups++
		path := strings.Fields(group.CommandPath())[1:]
		with := func(more ...string) []string { return append(slices.Clone(path), more...) }

		for _, args := range [][]string{
			with("zzzz"),
			with("zzzz", "--output", "json"),
			with("--output", "json", "zzzz"),
			append([]string{"--config-dir", "x"}, with("zzzz")...),
			with("zzzz", "--flag-of-the-intended-command"),
		} {
			cmd, err := unknownSubcommand(newRootCmd(), args)
			if err == nil || !strings.Contains(err.Error(), `unknown command "zzzz" for "`+group.CommandPath()+`"`) {
				t.Errorf("%v: got %v", args, err)
				continue
			}
			if code, _ := classifyCommandFailure(cmd, err, false); code != telemetry.ErrUsage {
				t.Errorf("%v: classified as %s", args, code)
			}
			if name, _, ok := reportedName(cmd); ok && !strings.Contains(string(body), `"`+name+`"`) {
				t.Errorf("%v: %q is not a published telemetry name", args, name)
			}
		}
		// A group on its own, help, and real subcommands stay with cobra.
		for _, args := range [][]string{
			path, with("--help"), with("-h"), with("--output", "json"), with("zzzz", "--help"),
			append([]string{"help"}, with("zzzz")...), append([]string{"__complete"}, with("z")...),
			with(group.Commands()[0].Name()),
		} {
			if _, err := unknownSubcommand(newRootCmd(), args); err != nil {
				t.Errorf("%v: got %v", args, err)
			}
		}
	}
	if groups < 20 {
		t.Errorf("walked only %d groups", groups)
	}
}

func TestUnknownSubcommandProcess(t *testing.T) {
	const dead = "http://127.0.0.1:1"
	for _, tc := range []struct {
		args  []string
		plain string
	}{
		{[]string{"quote", "gte"}, "Error: unknown command \"gte\" for \"tossctl quote\"\n\nDid you mean this?\n\tget\n\nRun 'tossctl quote --help' for usage.\n"},
		{[]string{"portfolio", "positon"}, "Error: unknown command \"positon\" for \"tossctl portfolio\"\n\nDid you mean this?\n\tpositions\n\nRun 'tossctl portfolio --help' for usage.\n"},
		{[]string{"orders", "lst", "--output", "json"}, "Error: unknown command \"lst\" for \"tossctl orders\"\n\nDid you mean this?\n\tlist\n\nRun 'tossctl orders --help' for usage.\n"},
		{[]string{"market", "earnings", "lst"}, "Error: invalid event id \"lst\": expected a positive integer\n"},
		{[]string{"order", "xyzzy"}, "Error: unknown command \"xyzzy\" for \"tossctl order\"\nRun 'tossctl order --help' for usage.\n"},
	} {
		if got := runProcess(t, dead, nil, tc.args...); got != (processError{"", tc.plain, 1}) {
			t.Errorf("%v: got %+v", tc.args, got)
		}
		got := runProcess(t, dead, []string{errorFormatEnv + "=json"}, tc.args...)
		var reply struct {
			Error errorReport `json:"error"`
		}
		if err := json.Unmarshal([]byte(got.stderr), &reply); err != nil || got.stdout != "" || got.code != 1 ||
			reply.Error.Code != telemetry.ErrUsage || reply.Error.Retryable {
			t.Errorf("%v: got %+v (%v)", tc.args, got, err)
		}
		// Reported once, as a usage error of the group; the typed word stays local.
		got = runProcess(t, dead, []string{telemetry.EnvPreview + "=1"}, tc.args...)
		if strings.Count(got.stderr, "telemetry preview") != 1 || !strings.Contains(got.stderr, `"command":"`+tc.args[0]) ||
			!strings.Contains(got.stderr, `"error":"usage"`) {
			t.Errorf("%v: telemetry %q", tc.args, got.stderr)
		}
	}
	for _, args := range [][]string{{"quote"}, {"quote", "--help"}, {"help", "quote"}, {"__complete", "quote", "ge"}, {"completion", "bash"}} {
		if got := runProcess(t, dead, nil, args...); got.code != 0 || got.stdout == "" {
			t.Errorf("%v: got %+v", args, got)
		}
	}
}
