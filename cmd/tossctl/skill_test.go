package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/jsoninput"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/skill"
)

func TestSkillInstallCommandWritesFiles(t *testing.T) {
	dir := t.TempDir()
	cmd := newSkillInstallCmd(&rootOptions{})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--dir", dir})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}

	for _, rel := range []string{"SKILL.md", filepath.Join("references", "operations.md")} {
		if _, err := os.Stat(filepath.Join(dir, "tossctl", rel)); err != nil {
			t.Fatalf("%s not installed: %v", rel, err)
		}
	}
	if !strings.Contains(out.String(), "Installed the tossctl skill") {
		t.Fatalf("missing confirmation line, got: %q", out.String())
	}
	if !strings.Contains(out.String(), "Restart your Claude client") {
		t.Fatalf("missing restart hint, got: %q", out.String())
	}
}

// The doctor nudge must never corrupt machine-readable output, must appear when
// the skill is absent, and must stay quiet once it is installed.

func TestSkillHintSuppressedForJSON(t *testing.T) {
	var buf bytes.Buffer
	writeSkillInstallHintIfNeeded(&buf, output.FormatJSON)
	if buf.Len() != 0 {
		t.Fatalf("hint leaked into non-table output: %q", buf.String())
	}
}

func TestSkillHintShownWhenNotInstalled(t *testing.T) {
	t.Setenv("CLAUDE_SKILLS_DIR", t.TempDir()) // empty → not installed
	var buf bytes.Buffer
	writeSkillInstallHintIfNeeded(&buf, output.FormatTable)
	if !strings.Contains(buf.String(), "tossctl skill install") {
		t.Fatalf("expected install hint, got: %q", buf.String())
	}
}

func TestSkillHintSilentWhenInstalled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_SKILLS_DIR", dir)
	if _, err := skill.Install(dir); err != nil {
		t.Fatalf("Install: %v", err)
	}
	var buf bytes.Buffer
	writeSkillInstallHintIfNeeded(&buf, output.FormatTable)
	if buf.Len() != 0 {
		t.Fatalf("hint shown though skill is installed: %q", buf.String())
	}
}

var (
	codeSpanRE   = regexp.MustCompile("`([^`]+)`")
	mcpExampleRE = regexp.MustCompile(`^(list_operations|describe_operation|call_operation) (\{.*\})$`)
	operationRE  = regexp.MustCompile(`^[a-z]+(_[a-z]+)*\*?$`)
)

// checkCall validates parameters the way a real call does, stopping before any
// backend is needed.
func checkCall(catalog *mcp.Catalog, id string, params map[string]any) error {
	_, err := catalog.Call(context.Background(), nil, id, params)
	if err != nil && strings.Contains(err.Error(), "dependencies are not configured") {
		return nil
	}
	return err
}

// Agents copy the skill's examples verbatim, so each must be a command or tool
// call that works as written: no placeholders, no unknown flags or parameters.
func TestSkillExamplesAreRunnable(t *testing.T) {
	data, err := os.ReadFile("../../skills/tossctl/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	catalog := mcp.NewCatalog()
	counts := map[string]int{}
	for _, span := range codeSpanRE.FindAllStringSubmatch(string(data), -1) {
		example := strings.Join(strings.Fields(span[1]), " ")
		if err := checkSkillExample(catalog, example, counts); err != nil {
			t.Errorf("`%s`: %v", example, err)
		}
	}
	for _, kind := range []string{"tossctl", "tossctl ops call", "list_operations", "describe_operation", "call_operation"} {
		if counts[kind] == 0 {
			t.Errorf("no %s example was checked", kind)
		}
	}
}

func checkSkillExample(catalog *mcp.Catalog, example string, counts map[string]int) error {
	if args, ok := strings.CutPrefix(example, "tossctl "); ok {
		counts["tossctl"]++
		return checkCLIExample(catalog, splitQuoted(args), counts)
	}
	match := mcpExampleRE.FindStringSubmatch(example)
	if match == nil {
		return nil
	}
	counts[match[1]]++
	var args struct {
		Query     *string        `json:"query"`
		Operation string         `json:"operation"`
		Params    map[string]any `json:"params"`
		Fields    []string       `json:"fields"`
	}
	decoder := json.NewDecoder(strings.NewReader(match[2]))
	decoder.DisallowUnknownFields()
	decoder.UseNumber() // as the server does
	if err := decoder.Decode(&args); err != nil {
		return err
	}
	switch match[1] {
	case "list_operations":
		if args.Query != nil && len(catalog.List(*args.Query, 0)) == 0 {
			return fmt.Errorf("the query finds nothing")
		}
	case "describe_operation":
		if _, ok := catalog.Get(args.Operation); !ok {
			return fmt.Errorf("unknown operation %q", args.Operation)
		}
	case "call_operation":
		if err := (output.JSONOptions{Fields: args.Fields}).Validate(); err != nil {
			return err
		}
		return checkCall(catalog, args.Operation, args.Params)
	}
	return nil
}

func checkCLIExample(catalog *mcp.Catalog, args []string, counts map[string]int) error {
	cmd, rest, err := newRootCmd().Find(args)
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	positional := cmd.Flags().Args()
	if !cmd.Runnable() {
		if len(positional) > 0 {
			return fmt.Errorf("unknown command %q for %q", positional[0], cmd.CommandPath())
		}
		return nil // naming a command group
	}
	if err := cmd.ValidateArgs(positional); err != nil {
		return err
	}
	switch cmd.CommandPath() {
	case "tossctl ops list":
		if query, _ := cmd.Flags().GetString("query"); len(catalog.List(query, 0)) == 0 {
			return fmt.Errorf("the query finds nothing")
		}
	case "tossctl ops describe":
		if _, ok := catalog.Get(positional[0]); !ok {
			return fmt.Errorf("unknown operation %q", positional[0])
		}
	case "tossctl ops call":
		counts["tossctl ops call"]++
		raw, _ := cmd.Flags().GetString("params")
		var params map[string]any
		if err := jsoninput.Decode([]byte(raw), &params); err != nil {
			return err
		}
		return checkCall(catalog, positional[0], params)
	}
	return nil
}

// splitQuoted splits a command line on spaces, honoring simple quotes.
func splitQuoted(line string) []string {
	var args []string
	for _, m := range regexp.MustCompile(`'([^']*)'|"([^"]*)"|(\S+)`).FindAllStringSubmatch(line, -1) {
		args = append(args, m[1]+m[2]+m[3])
	}
	return args
}

// The task table sends agents to operations by name; each name must exist.
func TestSkillTaskTableNamesRealOperations(t *testing.T) {
	data, err := os.ReadFile("../../skills/tossctl/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(data), "## 5. Common tasks")
	if !ok {
		t.Fatal("task table heading not found")
	}
	catalog := mcp.NewCatalog()
	checked := 0
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| The user") {
			continue
		}
		for _, span := range codeSpanRE.FindAllStringSubmatch(line, -1) {
			name := span[1]
			checked++
			if prefix, wildcard := strings.CutSuffix(name, "*"); wildcard {
				if !slices.ContainsFunc(catalog.List("", 0), func(op ops.Operation) bool { return strings.HasPrefix(op.ID, prefix) }) {
					t.Errorf("no operation matches %q", name)
				}
			} else if _, ok := catalog.Get(name); !ok || !operationRE.MatchString(name) {
				t.Errorf("unknown operation %q in: %s", name, line)
			}
		}
	}
	if checked < 20 {
		t.Errorf("only %d names checked", checked)
	}
}
