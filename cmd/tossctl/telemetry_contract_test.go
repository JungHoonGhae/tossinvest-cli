package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
)

const (
	telemetryContract = "../../website-fumadocs/lib/telemetry-contract.json"
	updateContractEnv = "UPDATE_TELEMETRY_CONTRACT"
)

type contractCommands struct {
	CLI []string `json:"cli"`
	MCP []string `json:"mcp"`
}

// TestTelemetryContract keeps the collector's copy of the schema and command
// names in step with this binary. The website is built without the rest of the
// repository, so it cannot read them from here.
//
// Names are only ever added: releases that still have a removed command keep
// reporting it, and the collector must keep accepting it.
func TestTelemetryContract(t *testing.T) {
	committed, err := os.ReadFile(telemetryContract)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var previous struct {
		Commands contractCommands `json:"commands"`
	}
	if len(committed) > 0 {
		if err := json.Unmarshal(committed, &previous); err != nil {
			t.Fatal(err)
		}
	}
	commands := previous.Commands
	root := newRootCmd()
	root.InitDefaultHelpCmd() // cobra adds it on Execute
	for _, cmd := range allCommands(root) {
		if name, _, ok := reportedName(cmd); ok {
			commands.CLI = append(commands.CLI, name)
		}
	}
	for _, op := range mcp.NewCatalog(featuregate.PaperTrading).List("", 0) {
		commands.MCP = append(commands.MCP, op.ID)
	}
	for _, names := range []*[]string{&commands.CLI, &commands.MCP} {
		slices.Sort(*names)
		*names = slices.Compact(*names)
	}

	schema, err := os.ReadFile("../../schemas/telemetry.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	encoder := json.NewEncoder(&want)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Comment  string           `json:"$comment"`
		Schema   json.RawMessage  `json:"schema"`
		Commands contractCommands `json:"commands"`
	}{
		"GENERATED, do not edit. Run: " + updateContractEnv + "=1 go test ./cmd/tossctl -run TestTelemetryContract",
		schema, commands,
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(want.Bytes(), bytes.ReplaceAll(committed, []byte("\r\n"), []byte("\n"))) {
		return
	}
	if os.Getenv(updateContractEnv) == "" {
		t.Fatalf("%s is out of date; run: %s=1 go test ./cmd/tossctl -run TestTelemetryContract", telemetryContract, updateContractEnv)
	}
	if err := os.WriteFile(telemetryContract, want.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
