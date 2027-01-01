package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/atomicfile"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
	"github.com/JungHoonGhae/tossinvest-cli/internal/version"
)

const (
	SchemaVersion = 5
	// DefaultSchemaURL is derived from version.Repo (single source of truth).
	DefaultSchemaURL = "https://raw.githubusercontent.com/" + version.Repo + "/main/schemas/config.schema.json"
)

type DangerousAutomation struct {
	AcceptFXConsent bool `json:"accept_fx_consent"`
}

type Trading struct {
	Place                 bool                `json:"place"`
	Sell                  bool                `json:"sell"`
	Fractional            bool                `json:"fractional"`
	Cancel                bool                `json:"cancel"`
	Amend                 bool                `json:"amend"`
	Conditional           bool                `json:"conditional"`
	StrategyDelete        bool                `json:"strategy_delete"`
	AllowLiveOrderActions bool                `json:"allow_live_order_actions"`
	DangerousAutomation   DangerousAutomation `json:"dangerous_automation"`
}

func (t Trading) EnabledActions() []string {
	enabled := []string{}
	if t.Place {
		enabled = append(enabled, "place")
	}
	if t.Sell {
		enabled = append(enabled, "sell")
	}
	if t.Fractional {
		enabled = append(enabled, "fractional")
	}
	if t.Cancel {
		enabled = append(enabled, "cancel")
	}
	if t.Amend {
		enabled = append(enabled, "amend")
	}
	if t.Conditional {
		enabled = append(enabled, "conditional")
	}
	if t.StrategyDelete {
		enabled = append(enabled, "strategy_delete")
	}
	return enabled
}

func (d DangerousAutomation) EnabledActions() []string {
	enabled := []string{}
	if d.AcceptFXConsent {
		enabled = append(enabled, "accept_fx_consent")
	}
	return enabled
}

// AnyMutationEnabled reports whether any order-mutation toggle is on.
// Used to decide whether trading-mutation commands are useful
// (vs. being a no-op because no action gate is open).
//
// Conditional counts: it gates live conditional-order place/cancel/modify
// (cmd/tossctl/conditional_gate.go), so a config with only Conditional on still
// has a live mutation path open.
func (t Trading) AnyMutationEnabled() bool {
	return t.Place || t.Cancel || t.Amend || t.Conditional || t.StrategyDelete
}

type UpdateCheck struct {
	Enabled bool `json:"enabled"`
}

// OpenAPI holds routing preferences for the official Toss Open API.
// Credential secrets are stored in a separate file (see paths.CredentialsFile).
type OpenAPI struct {
	Enabled  bool               `json:"enabled"`
	Prefer   routing.Preference `json:"prefer"`
	Fallback bool               `json:"fallback"`
	// AccountSeq pins the X-Tossinvest-Account sequence. 0 (default) means
	// unset: a single account resolves automatically, several are refused.
	AccountSeq int `json:"account_seq,omitempty"`
}

type Experimental struct {
	PaperTrading bool `json:"paper_trading"`
}

type File struct {
	Schema        string       `json:"$schema,omitempty"`
	SchemaVersion int          `json:"schema_version"`
	Trading       Trading      `json:"trading"`
	UpdateCheck   UpdateCheck  `json:"update_check"`
	OpenAPI       OpenAPI      `json:"openapi"`
	Experimental  Experimental `json:"experimental"`
}

type Status struct {
	ConfigFile          string       `json:"config_file"`
	Exists              bool         `json:"exists"`
	Schema              string       `json:"$schema,omitempty"`
	SchemaVersion       int          `json:"schema_version"`
	SourceSchemaVersion int          `json:"source_schema_version,omitempty"`
	LegacyFields        []string     `json:"legacy_fields,omitempty"`
	UnknownFields       []string     `json:"unknown_fields,omitempty"`
	Trading             Trading      `json:"trading"`
	UpdateCheck         UpdateCheck  `json:"update_check"`
	OpenAPI             OpenAPI      `json:"openapi"`
	Experimental        Experimental `json:"experimental"`
}

type InitResult struct {
	Status  Status `json:"status"`
	Created bool   `json:"created"`
}

type Service struct {
	path string
}

type legacyMetadata struct {
	SourceSchemaVersion int
	LegacyFields        []string
	// UnknownFields lists dotted config paths the loader does not recognize
	// (typos or newer-version keys). They are ignored, so doctor surfaces
	// them instead of letting the user believe they took effect.
	UnknownFields []string
}

type rawTrading struct {
	Grant                 *bool                   `json:"grant"`
	Place                 bool                    `json:"place"`
	Sell                  bool                    `json:"sell"`
	KR                    *bool                   `json:"kr"`
	Fractional            bool                    `json:"fractional"`
	Cancel                bool                    `json:"cancel"`
	Amend                 bool                    `json:"amend"`
	Conditional           bool                    `json:"conditional"`
	StrategyDelete        bool                    `json:"strategy_delete"`
	AllowLiveOrderActions *bool                   `json:"allow_live_order_actions"`
	AllowDangerousExecute *bool                   `json:"allow_dangerous_execute"`
	DangerousAutomation   *rawDangerousAutomation `json:"dangerous_automation"`
}

type rawDangerousAutomation struct {
	CompleteTradeAuth *bool `json:"complete_trade_auth"`
	AcceptProductAck  *bool `json:"accept_product_ack"`
	AcceptFXConsent   bool  `json:"accept_fx_consent"`
}

type rawUpdateCheck struct {
	Enabled *bool `json:"enabled"`
}

type rawOpenAPI struct {
	Enabled    *bool           `json:"enabled"`
	Prefer     json.RawMessage `json:"prefer"`
	Fallback   *bool           `json:"fallback"`
	AccountSeq *int            `json:"account_seq"`
}

type rawFile struct {
	Schema        string         `json:"$schema,omitempty"`
	SchemaVersion int            `json:"schema_version"`
	Trading       rawTrading     `json:"trading"`
	UpdateCheck   rawUpdateCheck `json:"update_check"`
	OpenAPI       *rawOpenAPI    `json:"openapi,omitempty"`
	Experimental  Experimental   `json:"experimental"`
}

func NewService(path string) *Service {
	return &Service{path: path}
}

func DefaultFile() File {
	return File{
		Schema:        DefaultSchemaURL,
		SchemaVersion: SchemaVersion,
		Trading:       Trading{},
		UpdateCheck:   UpdateCheck{Enabled: true},
		OpenAPI:       OpenAPI{Enabled: true, Prefer: routing.Auto, Fallback: true},
		Experimental:  Experimental{},
	}
}

func (s *Service) Load(context.Context) (File, error) {
	cfg, _, _, err := s.load()
	return cfg, err
}

func (s *Service) Status(context.Context) (Status, error) {
	cfg, exists, meta, err := s.load()
	if err != nil {
		return Status{}, err
	}
	return Status{
		ConfigFile:          s.path,
		Exists:              exists,
		Schema:              cfg.Schema,
		SchemaVersion:       cfg.SchemaVersion,
		SourceSchemaVersion: meta.SourceSchemaVersion,
		LegacyFields:        meta.LegacyFields,
		UnknownFields:       meta.UnknownFields,
		Trading:             cfg.Trading,
		UpdateCheck:         cfg.UpdateCheck,
		OpenAPI:             cfg.OpenAPI,
		Experimental:        cfg.Experimental,
	}, nil
}

// unknownConfigKeys lists dotted paths present in the raw file that no loader
// struct recognizes. The accepted sets derive from the raw structs' json tags
// via reflection, so they cannot drift from what load() actually reads.
func unknownConfigKeys(data []byte) []string {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	var walk func(prefix string, obj map[string]any, t reflect.Type)
	walk = func(prefix string, obj map[string]any, t reflect.Type) {
		for t.Kind() == reflect.Ptr {
			t = t.Elem()
		}
		known := map[string]reflect.Type{}
		if t.Kind() == reflect.Struct {
			for i := range t.NumField() {
				name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
				if name == "" || name == "-" {
					continue
				}
				known[strings.ToLower(name)] = t.Field(i).Type
			}
		}
		for k, val := range obj {
			path := prefix + k
			ft, ok := known[strings.ToLower(k)] // encoding/json matches keys case-insensitively
			if !ok {
				out = append(out, path)
				continue
			}
			sub, ok := val.(map[string]any)
			if !ok {
				continue
			}
			st := ft
			for st.Kind() == reflect.Ptr {
				st = st.Elem()
			}
			if st.Kind() == reflect.Struct {
				walk(path+".", sub, st)
			}
		}
	}
	walk("", root, reflect.TypeOf(rawFile{}))
	sort.Strings(out)
	return out
}

func (s *Service) Init(context.Context) (InitResult, error) {
	if _, err := os.Stat(s.path); err == nil {
		status, err := s.Status(context.Background())
		if err != nil {
			return InitResult{}, err
		}
		return InitResult{Status: status, Created: false}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return InitResult{}, err
	}

	cfg := DefaultFile()
	if err := s.save(cfg); err != nil {
		return InitResult{}, err
	}
	status, err := s.Status(context.Background())
	if err != nil {
		return InitResult{}, err
	}
	return InitResult{Status: status, Created: true}, nil
}

func (s *Service) load() (File, bool, legacyMetadata, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultFile(), false, legacyMetadata{}, nil
		}
		return File{}, false, legacyMetadata{}, err
	}

	var raw rawFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return File{}, true, legacyMetadata{}, err
	}
	if raw.SchemaVersion > SchemaVersion {
		return File{}, true, legacyMetadata{}, fmt.Errorf("config schema_version %d is newer than this tossctl supports (%d); update tossctl or fix the file", raw.SchemaVersion, SchemaVersion)
	}
	cfg := DefaultFile()
	meta := legacyMetadata{UnknownFields: unknownConfigKeys(data)}

	if raw.Schema != "" {
		cfg.Schema = raw.Schema
	}
	sourceSchemaVersion := raw.SchemaVersion
	if sourceSchemaVersion == 0 {
		sourceSchemaVersion = SchemaVersion
	}
	meta.SourceSchemaVersion = sourceSchemaVersion

	cfg.Trading.Place = raw.Trading.Place
	cfg.Trading.Sell = raw.Trading.Sell
	cfg.Trading.Fractional = raw.Trading.Fractional
	cfg.Trading.Cancel = raw.Trading.Cancel
	cfg.Trading.Amend = raw.Trading.Amend
	cfg.Trading.Conditional = raw.Trading.Conditional
	cfg.Trading.StrategyDelete = raw.Trading.StrategyDelete

	// trading.grant was removed in v0.4.3 — it gated nothing that the other
	// per-action toggles + allow_live_order_actions didn't already gate. We
	// still parse it so an old config with `grant` present doesn't fail to
	// load, and surface it in LegacyFields so the doctor can flag it.
	if raw.Trading.Grant != nil {
		meta.LegacyFields = append(meta.LegacyFields, "trading.grant")
	}

	// trading.kr was removed in v0.5.2 — it was an asymmetric market-scope gate
	// (KR required opt-in while US was always allowed), which is not a risk axis:
	// a KR order is no riskier than a US one. Markets are now treated symmetrically
	// (place + allow_live_order_actions gate both). Parsed only to flag as legacy.
	if raw.Trading.KR != nil {
		meta.LegacyFields = append(meta.LegacyFields, "trading.kr")
	}

	switch {
	case raw.Trading.AllowLiveOrderActions != nil:
		cfg.Trading.AllowLiveOrderActions = *raw.Trading.AllowLiveOrderActions
	case raw.Trading.AllowDangerousExecute != nil:
		cfg.Trading.AllowLiveOrderActions = *raw.Trading.AllowDangerousExecute
		meta.LegacyFields = append(meta.LegacyFields, "trading.allow_dangerous_execute")
	}

	if raw.Trading.DangerousAutomation != nil {
		cfg.Trading.DangerousAutomation.AcceptFXConsent = raw.Trading.DangerousAutomation.AcceptFXConsent
		// complete_trade_auth / accept_product_ack were removed in v0.4.3
		// — never wired to any behavior. Legacy key detection only.
		if raw.Trading.DangerousAutomation.CompleteTradeAuth != nil {
			meta.LegacyFields = append(meta.LegacyFields, "trading.dangerous_automation.complete_trade_auth")
		}
		if raw.Trading.DangerousAutomation.AcceptProductAck != nil {
			meta.LegacyFields = append(meta.LegacyFields, "trading.dangerous_automation.accept_product_ack")
		}
	}

	if cfg.Schema == "" {
		cfg.Schema = DefaultSchemaURL
	}
	cfg.SchemaVersion = SchemaVersion

	if raw.UpdateCheck.Enabled != nil {
		cfg.UpdateCheck.Enabled = *raw.UpdateCheck.Enabled
	}

	// OpenAPI: absent block → defaults (Enabled=true, Prefer="auto", Fallback=true).
	// Present block: merge per-field defaults and reject an explicitly invalid Prefer.
	if raw.OpenAPI != nil {
		if raw.OpenAPI.Enabled != nil {
			cfg.OpenAPI.Enabled = *raw.OpenAPI.Enabled
		}
		if raw.OpenAPI.Fallback != nil {
			cfg.OpenAPI.Fallback = *raw.OpenAPI.Fallback
		}
		if raw.OpenAPI.AccountSeq != nil {
			if *raw.OpenAPI.AccountSeq < 0 {
				return File{}, true, meta, fmt.Errorf("invalid openapi.account_seq value %d: must be 0 (unset) or positive", *raw.OpenAPI.AccountSeq)
			}
			cfg.OpenAPI.AccountSeq = *raw.OpenAPI.AccountSeq
		}
		if raw.OpenAPI.Prefer != nil {
			var value *string
			if err := json.Unmarshal(raw.OpenAPI.Prefer, &value); err != nil {
				return File{}, true, meta, fmt.Errorf("invalid openapi.prefer: %w", err)
			}
			if value == nil {
				return File{}, true, meta, fmt.Errorf("invalid openapi.prefer value %s: must be one of auto, wts, openapi", raw.OpenAPI.Prefer)
			}
			norm, ok := routing.ParsePreference(*value)
			if !ok {
				return File{}, true, meta, fmt.Errorf("invalid openapi.prefer value %q: must be one of auto, wts, openapi", *value)
			}
			cfg.OpenAPI.Prefer = norm
		}
	}
	cfg.Experimental = raw.Experimental

	return cfg, true, meta, nil
}

func (s *Service) SetExperimentalPaperTrading(ctx context.Context, enabled bool) error {
	cfg, _, _, err := s.load()
	if err != nil {
		return err
	}
	cfg.Experimental.PaperTrading = enabled
	return s.save(cfg)
}

func (s *Service) save(cfg File) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	return atomicfile.WriteFile(s.path, data, 0o600)
}
