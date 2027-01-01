package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
)

func TestStatusFallsBackToDefaultWhenConfigIsMissing(t *testing.T) {
	service := NewService(filepath.Join(t.TempDir(), "config.json"))

	status, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status returned error: %v", err)
	}
	if status.Exists {
		t.Fatal("expected config to be absent")
	}
	if status.SchemaVersion != SchemaVersion {
		t.Fatalf("expected schema version %d, got %d", SchemaVersion, status.SchemaVersion)
	}
	if status.Trading.Place {
		t.Fatal("expected place to be disabled by default")
	}
	if status.Trading.AllowLiveOrderActions {
		t.Fatal("expected live order actions to be disabled by default")
	}
}

func TestInitCreatesDefaultConfig(t *testing.T) {
	service := NewService(filepath.Join(t.TempDir(), "config.json"))

	result, err := service.Init(context.Background())
	if err != nil {
		t.Fatalf("Init returned error: %v", err)
	}
	if !result.Created {
		t.Fatal("expected config file to be created")
	}
	if !result.Status.Exists {
		t.Fatal("expected config file to exist after init")
	}
	if result.Status.Schema != DefaultSchemaURL {
		t.Fatalf("expected schema url %q, got %q", DefaultSchemaURL, result.Status.Schema)
	}
	if result.Status.Trading.AllowLiveOrderActions {
		t.Fatal("expected live order actions to be disabled by default")
	}
}

func TestLoadTranslatesLegacyAllowDangerousExecute(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "$schema": "https://raw.githubusercontent.com/JungHoonGhae/tossinvest-cli/main/schemas/config.schema.json",
  "schema_version": 1,
  "trading": {
    "place": true,
    "cancel": false,
    "amend": false,
    "allow_dangerous_execute": true
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile returned error: %v", err)
	}

	service := NewService(configPath)

	status, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status returned error: %v", err)
	}
	if status.SchemaVersion != SchemaVersion {
		t.Fatalf("expected effective schema version %d, got %d", SchemaVersion, status.SchemaVersion)
	}
	if status.SourceSchemaVersion != 1 {
		t.Fatalf("expected source schema version 1, got %d", status.SourceSchemaVersion)
	}
	if !status.Trading.AllowLiveOrderActions {
		t.Fatal("expected legacy allow_dangerous_execute to translate into allow_live_order_actions")
	}
	if len(status.LegacyFields) != 1 || status.LegacyFields[0] != "trading.allow_dangerous_execute" {
		t.Fatalf("unexpected legacy fields: %#v", status.LegacyFields)
	}
}

func TestLoadDefaultsSellToFalseWhenFieldMissing(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 2,
  "trading": {
    "place": true,
    "cancel": false,
    "amend": false,
    "allow_live_order_actions": true,
    "dangerous_automation": {
      "accept_fx_consent": false
    }
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile returned error: %v", err)
	}

	service := NewService(configPath)
	cfg, err := service.Load(context.Background())
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.Trading.Sell {
		t.Fatal("expected Sell to default to false when field is missing from config")
	}
	if !cfg.Trading.Place {
		t.Fatal("expected Place to be true")
	}
}

func TestLoadParsesSellTrue(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 2,
  "trading": {
    "place": true,
    "sell": true,
    "cancel": false,
    "amend": false,
    "allow_live_order_actions": true,
    "dangerous_automation": {
      "accept_fx_consent": false
    }
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile returned error: %v", err)
	}

	service := NewService(configPath)
	cfg, err := service.Load(context.Background())
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if !cfg.Trading.Sell {
		t.Fatal("expected Sell to be true")
	}
}

func TestEnabledActionsIncludesSell(t *testing.T) {
	trading := Trading{
		Place: true,
		Sell:  true,
	}
	enabled := trading.EnabledActions()
	found := false
	for _, action := range enabled {
		if action == "sell" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected EnabledActions to include 'sell', got %v", enabled)
	}
}

func TestEnabledActionsExcludesSellWhenFalse(t *testing.T) {
	trading := Trading{
		Place: true,
		Sell:  false,
	}
	enabled := trading.EnabledActions()
	for _, action := range enabled {
		if action == "sell" {
			t.Fatalf("expected EnabledActions to exclude 'sell' when false, got %v", enabled)
		}
	}
}

// trading.conditional gates live conditional-order place/cancel/modify
// (cmd/tossctl/conditional_gate.go). It must be reported like any other
// mutation toggle: `tossctl doctor` and `tossctl config show` both derive their
// "is trading locked down?" answer from these two helpers, so omitting
// Conditional made them claim everything was disabled while conditional orders
// could execute live.
func TestEnabledActionsIncludesConditional(t *testing.T) {
	trading := Trading{Conditional: true}
	enabled := trading.EnabledActions()
	found := false
	for _, action := range enabled {
		if action == "conditional" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected EnabledActions to include 'conditional', got %v", enabled)
	}
}

func TestEnabledActionsExcludesConditionalWhenFalse(t *testing.T) {
	trading := Trading{Place: true, Conditional: false}
	for _, action := range trading.EnabledActions() {
		if action == "conditional" {
			t.Fatalf("expected EnabledActions to exclude 'conditional' when false, got %v", trading.EnabledActions())
		}
	}
}

func TestAnyMutationEnabledCountsConditional(t *testing.T) {
	// Conditional alone is enough to mean "a mutation path is open".
	trading := Trading{Conditional: true}
	if !trading.AnyMutationEnabled() {
		t.Fatal("expected AnyMutationEnabled to be true when only conditional is on")
	}

	if (Trading{}).AnyMutationEnabled() {
		t.Fatal("expected AnyMutationEnabled to be false when every toggle is off")
	}
}

func TestLoadFlagsKRAsLegacyField(t *testing.T) {
	// trading.kr was removed in v0.5.2 — a config that still carries it must
	// load fine (the value is ignored) and surface "trading.kr" as a legacy
	// field so the doctor / startup warning can flag it.
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 2,
  "trading": {
    "place": true,
    "sell": true,
    "kr": true,
    "cancel": false,
    "amend": false,
    "allow_live_order_actions": true,
    "dangerous_automation": {
      "accept_fx_consent": false
    }
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile returned error: %v", err)
	}

	service := NewService(configPath)
	status, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status returned error: %v", err)
	}
	found := false
	for _, f := range status.LegacyFields {
		if f == "trading.kr" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected trading.kr in LegacyFields, got %v", status.LegacyFields)
	}
}

func TestUpdateCheckDefaultsToEnabled(t *testing.T) {
	// 미존재 config: default file 가 UpdateCheck.Enabled = true 여야 한다.
	missing := NewService(filepath.Join(t.TempDir(), "config.json"))
	status, err := missing.Status(context.Background())
	if err != nil {
		t.Fatalf("Status returned error: %v", err)
	}
	if !status.UpdateCheck.Enabled {
		t.Fatal("expected update_check to default to enabled when config is missing")
	}

	// update_check 필드 미지정 config: 호환성을 위해 enabled 로 해석되어야 한다.
	legacyPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(legacyPath, []byte(`{"schema_version":2,"trading":{}}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(legacyPath).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.UpdateCheck.Enabled {
		t.Fatal("expected update_check to default to enabled when field is omitted")
	}
}

func TestUpdateCheckExplicitFalseIsRespected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"trading":{},"update_check":{"enabled":false}}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(path).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.UpdateCheck.Enabled {
		t.Fatal("expected explicit update_check.enabled=false to be respected")
	}
}

func TestInitCreatesDangerousAutomationDefaults(t *testing.T) {
	service := NewService(filepath.Join(t.TempDir(), "config.json"))

	result, err := service.Init(context.Background())
	if err != nil {
		t.Fatalf("Init returned error: %v", err)
	}
	if result.Status.Trading.DangerousAutomation.AcceptFXConsent {
		t.Fatal("expected accept_fx_consent to be disabled by default")
	}
	if result.Status.Experimental.PaperTrading {
		t.Fatal("expected paper trading experiment to be disabled by default")
	}
}

func TestExperimentalPaperTradingOptInPersistsAndCanBeDisabled(t *testing.T) {
	t.Parallel()
	service := NewService(filepath.Join(t.TempDir(), "config.json"))
	if _, err := service.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := service.SetExperimentalPaperTrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Experimental.PaperTrading {
		t.Fatal("expected paper trading experiment to be enabled")
	}
	if err := service.SetExperimentalPaperTrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	cfg, err = service.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Experimental.PaperTrading {
		t.Fatal("expected paper trading experiment to be disabled")
	}
}

func TestLoadDefaultsOpenAPI(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(filepath.Join(dir, "config.json"))
	cfg, err := svc.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OpenAPI.Enabled || cfg.OpenAPI.Prefer != routing.Auto || !cfg.OpenAPI.Fallback {
		t.Fatalf("unexpected openapi defaults: %+v", cfg.OpenAPI)
	}
}

func TestLoadOpenAPIFromExistingConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 3,
  "trading": {},
  "openapi": {
    "enabled": true,
    "prefer": "openapi",
    "fallback": false
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(configPath).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.OpenAPI.Enabled {
		t.Fatal("expected openapi.enabled to be true")
	}
	if cfg.OpenAPI.Prefer != routing.OpenAPI {
		t.Fatalf("expected prefer=openapi, got %q", cfg.OpenAPI.Prefer)
	}
	if cfg.OpenAPI.Fallback {
		t.Fatal("expected openapi.fallback to be false")
	}
}

func TestLoadOpenAPIAccountSeq(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 3,
  "trading": {},
  "openapi": {
    "enabled": true,
    "prefer": "auto",
    "fallback": true,
    "account_seq": 42
  }
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(configPath).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OpenAPI.AccountSeq != 42 {
		t.Fatalf("expected account_seq=42, got %d", cfg.OpenAPI.AccountSeq)
	}
}

func TestLoadOpenAPIRejectsNegativeAccountSeq(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 3,
  "trading": {},
  "openapi": {"account_seq": -1}
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err := NewService(configPath).Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), "openapi.account_seq") {
		t.Fatalf("expected openapi.account_seq rejection, got %v", err)
	}
}

func TestLoadOpenAPIRejectsInvalidPrefer(t *testing.T) {
	for _, tt := range []struct {
		name string
		raw  string
	}{
		{name: "unknown", raw: `"bogus"`},
		{name: "empty", raw: `""`},
		{name: "null", raw: `null`},
		{name: "non-string", raw: `42`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.json")
			data := []byte(fmt.Sprintf(`{
  "schema_version": 3,
  "trading": {},
  "openapi": {
    "enabled": true,
    "prefer": %s,
    "fallback": true
  }
			}`, tt.raw))
			if err := os.WriteFile(configPath, data, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			_, err := NewService(configPath).Load(context.Background())
			if err == nil {
				t.Fatal("expected invalid openapi.prefer to be rejected")
			}
			if !strings.Contains(err.Error(), "openapi.prefer") {
				t.Fatalf("error should identify openapi.prefer, got: %v", err)
			}
		})
	}
}

func TestLoadOpenAPIMissingPreferUsesDefault(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 3,
  "trading": {},
  "openapi": {"enabled": false}
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(configPath).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OpenAPI.Prefer != routing.Auto {
		t.Fatalf("missing openapi.prefer should use %q, got %q", routing.Auto, cfg.OpenAPI.Prefer)
	}
}

func TestLoadOpenAPIMissingBlockDefaultsApplied(t *testing.T) {
	// Old config without openapi block should get defaults.
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{"schema_version":2,"trading":{}}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := NewService(configPath).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.OpenAPI.Enabled || cfg.OpenAPI.Prefer != routing.Auto || !cfg.OpenAPI.Fallback {
		t.Fatalf("expected defaults when openapi block missing, got: %+v", cfg.OpenAPI)
	}
}

func TestDefaultPathsIncludesOpenAPIFiles(t *testing.T) {
	paths, err := DefaultPaths()
	if err != nil {
		t.Fatalf("DefaultPaths: %v", err)
	}
	if paths.CredentialsFile == "" {
		t.Fatal("expected CredentialsFile to be set")
	}
	if paths.TokenFile == "" {
		t.Fatal("expected TokenFile to be set")
	}
}

// TestLoadSurfacesUnknownKeys guards issue #19: keys the loader does not
// recognize (typically typos the user believes took effect) are reported
// instead of silently ignored. Keys differing only in case are known:
// encoding/json matches them case-insensitively, so they do take effect.
func TestLoadSurfacesUnknownKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{
  "schema_version": 3,
  "trading": {"palce": true, "Place": true, "Dangerous_Automation": {"complete_trade_auth": true, "bogus_nested": 1}},
  "OpenAPI": {"prefer": "auto", "bogus": 1},
  "top_extra": 1
}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	status, err := NewService(configPath).Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	want := map[string]bool{
		"top_extra": true, "trading.palce": true,
		"trading.Dangerous_Automation.bogus_nested": true,
		"OpenAPI.bogus": true,
	}
	for _, got := range status.UnknownFields {
		delete(want, got)
	}
	for missing := range want {
		t.Errorf("unknown key %q not surfaced, got %v", missing, status.UnknownFields)
	}
	if len(status.UnknownFields) != 4 {
		t.Errorf("unexpected unknown set: %v", status.UnknownFields)
	}
}

// TestLoadRejectsFutureSchemaVersion: a file written by a newer tossctl may
// carry semantics this binary cannot interpret — fail loudly instead of
// running on misunderstood config.
func TestLoadRejectsFutureSchemaVersion(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{"schema_version": 999, "trading": {}}`)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err := NewService(configPath).Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("expected schema_version rejection, got %v", err)
	}
}

// A config written before the setting existed must load with it off, and saving
// another setting must not drop it.
func TestStrategyDeleteSetting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "config.json")
	service := NewService(path)
	for body, want := range map[string]bool{
		`{"schema_version":1,"trading":{"cancel":true,"allow_live_order_actions":true}}`: false,
		`{"schema_version":1,"trading":{"strategy_delete":true}}`:                        true,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := service.Load(ctx)
		if err != nil || cfg.Trading.StrategyDelete != want {
			t.Errorf("%s: strategy_delete = %v, %v", body, cfg.Trading.StrategyDelete, err)
		}
		if got := slices.Contains(cfg.Trading.EnabledActions(), "strategy_delete"); got != want {
			t.Errorf("%s: EnabledActions = %v", body, cfg.Trading.EnabledActions())
		}
		if err := service.SetExperimentalPaperTrading(ctx, true); err != nil {
			t.Fatal(err)
		}
		if cfg, err = service.Load(ctx); err != nil || cfg.Trading.StrategyDelete != want {
			t.Errorf("%s: after saving another setting: %v, %v", body, cfg.Trading.StrategyDelete, err)
		}
	}
	if !(Trading{StrategyDelete: true}).AnyMutationEnabled() {
		t.Error("strategy_delete alone opens a mutation path")
	}
}
