// Package ops is the single registry of API operations — the one place where
// "this operation exists, takes these parameters, calls this typed client
// method, and is monitored by this probe" is declared.
//
// Two consumers derive from it:
//   - internal/mcp exposes the registry as an MCP catalog
//     (list_operations / describe_operation / call_operation);
//   - internal/monitor derives health probes from entries that declare one.
//
// A probe deliberately bypasses the typed client (raw method/URL/body plus a
// schema invariant) so that server-side contract changes are caught even when
// the client code is in lockstep — see the #29 regression. Probes are curated,
// not mandatory; aggregate operations may declare extra dependency probes while
// already-covered surfaces leave Probe nil to keep the live-API cron quiet.
//
// ponytail: operations are hand-registered. When the official OpenAPI surface
// stabilises further, this registry is the natural seam to generate directly
// from the spec (see docs/migration; project goal "discovery-based dynamic
// commands").
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hiddenholding"
	"github.com/JungHoonGhae/tossinvest-cli/internal/history"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/jsoninput"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/openapiip"
	"github.com/JungHoonGhae/tossinvest-cli/internal/papertrading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/pricealert"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	watchlistservice "github.com/JungHoonGhae/tossinvest-cli/internal/watchlist"
)

// Deps carries the backends a handler may need. Official-only read operations
// use Client; WTS reads and "auto" reads use WTS; write (order-mutation)
// order operations go through Trading, which applies the config gate, dry-run
// preview, and confirm-token flow — the same policy the `tossctl order` CLI
// enforces. Non-trading Open API allowlist changes go through OpenAPIIP, which
// owns its own preview/confirm/rollback transaction. Trading routes to an
// official-only broker, so order writes never touch a WTS session. Client and
// WTS are each optional (nil when that
// credential/session is absent); Catalog.Call checks the one an operation
// needs and returns a clear "run login" error when it is missing. Non-trading
// writes are routed through dedicated services that own the same
// preview/confirm/post-read boundary.
//
// WTS is the hybrid router rather than the bare web-session client, so agents
// get the same official→WTS fallback the CLI has always had (see
// internal/hybrid). With no official credentials the router degrades to a pure
// WTS passthrough, which is exactly the pre-hybrid behaviour.
type Deps struct {
	History        *history.Service
	Client         *official.Client
	WTS            *hybrid.Client
	Trading        *trading.Service
	OpenAPIIP      *openapiip.Service
	PriceAlerts    *pricealert.Service
	HiddenHoldings *hiddenholding.Service
	Watchlists     *watchlistservice.Service
	Paper          *papertrading.Service
	Auth           AuthStatus
}

// BackendStatus reports whether a backend is connected and, if known, when its
// credential/session expires. It carries no secrets — only a boolean and a
// timestamp — so it is safe to return to an agent.
type BackendStatus struct {
	Connected bool       `json:"connected"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// AuthStatus is the read-only auth snapshot returned by the auth_status
// operation: which backends are usable and when they expire. No key/secret or
// cookie value is ever included.
type AuthStatus struct {
	WTS      BackendStatus `json:"wts"`
	Official BackendStatus `json:"official"`
}

// Param describes a single input parameter of an operation.
type Param struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // "string" | "integer" | "number" | "boolean" | "string[]"
	Required bool   `json:"required"`
	Desc     string `json:"description,omitempty"`
}

type MutationRiskLevel string
type MutationReversibility string
type MutationAuthorizationMode string

const (
	MutationRiskPreference  MutationRiskLevel = "preference"
	MutationRiskDestructive MutationRiskLevel = "destructive"
	MutationRiskFinancial   MutationRiskLevel = "financial"
	MutationRiskSimulation  MutationRiskLevel = "simulation"

	MutationReversible   MutationReversibility = "reversible"
	MutationCompensating MutationReversibility = "compensating"
	MutationIrreversible MutationReversibility = "irreversible"
	MutationUnknown      MutationReversibility = "unknown"

	// Intent confirmation binds an exact mutation intent but does not imply
	// expiry or replay prevention. State confirmation additionally binds the
	// current server state; applying the change normally invalidates that token.
	// Bounded mandates are reserved for future automation operations whose
	// scope, limits, expiry, and kill switch are validated by a dedicated module.
	MutationAuthorizationIntent     MutationAuthorizationMode = "intent_confirmation"
	MutationAuthorizationState      MutationAuthorizationMode = "state_confirmation"
	MutationAuthorizationMandate    MutationAuthorizationMode = "bounded_mandate"
	MutationAuthorizationSimulation MutationAuthorizationMode = "simulation_execute"
)

// MutationPolicy makes every callable write's safety contract discoverable by
// how strong the guard must be and what can (or cannot) undo the action.
type MutationPolicy struct {
	RiskLevel         MutationRiskLevel         `json:"risk_level"`
	Reversibility     MutationReversibility     `json:"reversibility"`
	AuthorizationMode MutationAuthorizationMode `json:"authorization_mode"`
	RequiresPreview   bool                      `json:"requires_preview"`
	// Fresh means the token binds a current server-state snapshot. It does not
	// by itself promise one-time consumption; expiring operations say so explicitly.
	RequiresFreshConfirmation           bool   `json:"requires_fresh_confirmation"`
	RequiresConfigOptIn                 bool   `json:"requires_config_opt_in"`
	RequiresIrreversibleAcknowledgement bool   `json:"requires_irreversible_acknowledgement"`
	Verification                        string `json:"verification"`
}

func reversiblePreferenceMutation(verification string) *MutationPolicy {
	return &MutationPolicy{
		RiskLevel: MutationRiskPreference, Reversibility: MutationReversible,
		AuthorizationMode: MutationAuthorizationState,
		RequiresPreview:   true, RequiresFreshConfirmation: true, Verification: verification,
	}
}

func compensatingPreferenceMutation(verification string) *MutationPolicy {
	return &MutationPolicy{
		RiskLevel: MutationRiskPreference, Reversibility: MutationCompensating,
		AuthorizationMode: MutationAuthorizationState,
		RequiresPreview:   true, RequiresFreshConfirmation: true, Verification: verification,
	}
}

func financialMutation(verification string) *MutationPolicy {
	return &MutationPolicy{
		RiskLevel: MutationRiskFinancial, Reversibility: MutationIrreversible,
		AuthorizationMode: MutationAuthorizationIntent,
		RequiresPreview:   true, RequiresFreshConfirmation: false, RequiresConfigOptIn: true,
		Verification: verification,
	}
}

// financialStateMutation is a financial write whose token also binds the current
// server state, so a preview goes stale when its target changes.
func financialStateMutation(verification string) *MutationPolicy {
	policy := financialMutation(verification)
	policy.AuthorizationMode = MutationAuthorizationState
	policy.RequiresFreshConfirmation = true
	return policy
}

func destructiveMutation(verification string) *MutationPolicy {
	return &MutationPolicy{
		RiskLevel: MutationRiskDestructive, Reversibility: MutationIrreversible,
		AuthorizationMode: MutationAuthorizationState,
		RequiresPreview:   true, RequiresFreshConfirmation: true,
		RequiresIrreversibleAcknowledgement: true, Verification: verification,
	}
}

func simulationMutation(reversibility MutationReversibility, verification string) *MutationPolicy {
	return &MutationPolicy{
		RiskLevel: MutationRiskSimulation, Reversibility: reversibility,
		AuthorizationMode: MutationAuthorizationSimulation,
		RequiresPreview:   true, Verification: verification,
	}
}

// ProbeSpec declares the health probe for an operation: a raw HTTP request
// (bypassing the typed client on purpose) plus the smallest schema invariant
// that catches a contract change without false-positiving on unrelated fields.
type ProbeSpec struct {
	Name          string // probe name (stable; may differ from the operation ID)
	Method        string
	URL           string
	Body          string
	AccountScoped bool // inject the primary Securities accountKey header at runtime
	// WatchlistGroupScoped replaces {watchlistGroupId} with an ID read from
	// the authenticated user's watchlist-groups probe.
	WatchlistGroupScoped bool
	Check                func(status int, body []byte) error
}

// Operation is one callable API operation in the registry.
type Operation struct {
	ID string `json:"id"`
	// Aliases are accepted for backward compatibility but are not separate
	// operations. Discovery returns the canonical ID so terminology can improve
	// without duplicating handlers, probes, or operation counts.
	Aliases []string `json:"aliases,omitempty"`
	Method  string   `json:"method"`
	Path    string   `json:"path"`
	// Domain is the product area and stays independent of Backend, the access
	// channel. For example, a Securities operation can use official or WTS.
	Domain string `json:"domain"`
	// Environment distinguishes isolated simulation ledgers from the ordinary
	// production account surface. It is explicit on paper operations.
	Environment string `json:"environment,omitempty"`
	// Experimental names the opt-in feature gate for a rolling operation. An
	// empty value means the operation is part of the stable catalog.
	Experimental string `json:"experimental,omitempty"`
	Category     string `json:"category"`
	// Summary is paid for on every unfiltered list_operations call, so it says
	// only what is needed to pick the operation.
	Summary string `json:"summary"`
	// Notes holds the rest of what a caller should know: paging, null rules, how
	// to read the result. describe_operation shows it and search looks in it.
	Notes string `json:"notes,omitempty"`
	// Write marks state-changing operations. Live and preference writes require
	// execute plus a confirmation token; isolated simulation_execute writes require
	// execute without conferring live authority. Future mandate-driven operations
	// must declare bounded_mandate instead of pretending confirmation was bypassed.
	Write bool `json:"write"`
	// Mutation is present for every Write operation and absent for reads. It is
	// deliberately explicit so agents do not infer safety from HTTP verbs.
	Mutation *MutationPolicy `json:"mutation,omitempty"`
	// Backend selects which authenticated client the operation needs: "" (default)
	// = the official Open API client; "wts" = the web-session client; "auto" =
	// either one, because the hybrid router serves it (tries official, falls back
	// to WTS). Catalog.Call verifies the matching client is present before
	// dispatching.
	Backend string  `json:"backend,omitempty"`
	Params  []Param `json:"params"`
	// Probe, when set, is the primary monitoring spec derived by internal/monitor.
	// Curated — nil on operations whose surface is already covered.
	Probe *ProbeSpec `json:"-"`
	// ExtraProbes cover additional HTTP dependencies of aggregate operations.
	// They are kept out of the public operation schema just like Probe.
	ExtraProbes []ProbeSpec `json:"-"`
	// ProbeRefs name shared probe specs used by more than one operation. The
	// shared request runs once even when several operations depend on it.
	ProbeRefs []string `json:"-"`
	// handler executes the operation against the given backends.
	handler func(ctx context.Context, d *Deps, args map[string]any) (any, error)
}

// OperationListItem is the compact discovery shape shared by the CLI and MCP
// adapters. Keeping the projection beside Operation prevents the two machine
// surfaces from drifting when aliases or mutation policy fields evolve.
type OperationListItem struct {
	ID           string   `json:"id"`
	Aliases      []string `json:"aliases,omitempty"`
	Domain       string   `json:"domain"`
	Environment  string   `json:"environment,omitempty"`
	Experimental string   `json:"experimental,omitempty"`
	Category     string   `json:"category"`
	Summary      string   `json:"summary"`
	Write        bool     `json:"write,omitempty"`
	Backend      string   `json:"backend,omitempty"`
	Required     []string `json:"required,omitempty"`
}

// Catalog is the immutable registry of operations, indexed by ID.
type Catalog struct {
	ops                []Operation
	byID               map[string]Operation
	enabledExperiments map[string]bool
	readOnly           bool
}

// NewCatalog builds the operation catalog (official reads, WTS reads, gated
// order mutations, and gated non-trading settings mutations).
func NewCatalog(enabledExperiments ...string) *Catalog {
	ops := append(readOperations(), writeOperations()...)
	ops = append(ops, wtsOperations()...)
	ops = append(ops, researchOperations()...)
	ops = append(ops, settingsOperations()...)
	ops = append(ops, historyOperations()...)
	ops = append(ops, paperOperations()...)
	byID := make(map[string]Operation, len(ops))
	for i := range ops {
		if ops[i].Domain == "" {
			ops[i].Domain = "securities"
		}
		o := ops[i]
		byID[o.ID] = o
		for _, alias := range o.Aliases {
			byID[alias] = o
		}
	}
	enabled := make(map[string]bool, len(enabledExperiments))
	for _, experiment := range enabledExperiments {
		enabled[experiment] = true
	}
	return &Catalog{ops: ops, byID: byID, enabledExperiments: enabled}
}

// ReadOnly returns a view of the catalog without state-changing operations:
// they are absent from discovery and Call refuses them, previews included,
// whatever the local trading config allows.
func (c *Catalog) ReadOnly() *Catalog {
	view := *c
	view.readOnly = true
	return &view
}

func (o Operation) changesState() bool { return o.Write || o.Mutation != nil }

func (c *Catalog) visible(o Operation) bool {
	if c.readOnly && o.changesState() {
		return false
	}
	return o.Experimental == "" || c.enabledExperiments[o.Experimental]
}

// List returns operations whose searchable text contains every word of query
// (case-insensitive, any order). Operations containing the whole phrase come
// first; otherwise catalog order is kept. An empty query returns all operations.
// When nothing contains every word, filler words such as 조회 are ignored.
// The result is capped at limit (<=0 means the default of 200).
func (c *Catalog) List(query string, limit int) []Operation {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	words := strings.Fields(strings.ToLower(query))
	found := c.matching(words)
	if len(found) == 0 {
		rest := slices.DeleteFunc(slices.Clone(words), func(w string) bool { return slices.Contains(fillerWords, w) })
		if len(rest) > 0 && len(rest) < len(words) {
			found = c.matching(rest)
		}
	}
	return found[:min(limit, len(found))]
}

func (c *Catalog) matching(words []string) []Operation {
	phrase := strings.Join(words, " ")
	out := make([]Operation, 0, len(c.ops))
	var wordsOnly []Operation
	for _, o := range c.ops {
		if !c.visible(o) {
			continue
		}
		text := o.searchText()
		switch {
		case strings.Contains(text, phrase):
			out = append(out, o)
		case !slices.ContainsFunc(words, func(w string) bool { return !matchesWord(text, w) }):
			wordsOnly = append(wordsOnly, o)
		}
	}
	return append(out, wordsOnly...)
}

// ListItems returns the compact, adapter-independent discovery projection.
func (c *Catalog) ListItems(query string, limit int) []OperationListItem {
	operations := c.List(query, limit)
	items := make([]OperationListItem, 0, len(operations))
	for _, operation := range operations {
		items = append(items, OperationListItem{
			ID: operation.ID, Aliases: operation.Aliases,
			Domain: operation.Domain, Environment: operation.Environment, Experimental: operation.Experimental, Category: operation.Category,
			Summary: operation.Summary, Write: operation.Write,
			Backend: operation.Backend, Required: operation.RequiredNames(),
		})
	}
	return items
}

// Count returns the complete registry size without applying List's public
// response cap. Use it for runtime-derived documentation and health checks.
func (c *Catalog) Count() int {
	if c == nil {
		return 0
	}
	count := 0
	for _, operation := range c.ops {
		if c.visible(operation) {
			count++
		}
	}
	return count
}

// Get returns the operation with the given ID.
func (c *Catalog) Get(id string) (Operation, bool) {
	o, ok := c.byID[id]
	return o, ok && c.visible(o)
}

// Probes returns the probe specs declared by registry entries, in catalog order.
func (c *Catalog) Probes() []ProbeSpec {
	var out []ProbeSpec
	referenced := make(map[string]bool)
	for _, o := range c.ops {
		if !c.visible(o) {
			continue
		}
		if o.Probe != nil {
			out = append(out, *o.Probe)
		}
		out = append(out, o.ExtraProbes...)
		for _, name := range o.ProbeRefs {
			referenced[name] = true
		}
	}
	for _, probe := range sharedWTSProbes() {
		if referenced[probe.Name] {
			out = append(out, probe)
		}
	}
	return out
}

// notedResult is a payload plus a remark its JSON shape has no room for. It
// marshals as the payload alone.
type notedResult struct {
	payload any
	notice  string
}

func (r notedResult) MarshalJSON() ([]byte, error) { return json.Marshal(r.payload) }

// Notice returns the remark a Call result carries, or "". Callers must deliver
// it beside the payload; read it before projecting the result.
func Notice(result any) string {
	r, _ := result.(notedResult)
	return r.notice
}

// Call validates and normalizes arguments from the operation's declared Param
// contract before dispatching to its handler. It returns the operation's result
// payload.
func (c *Catalog) Call(ctx context.Context, deps *Deps, id string, args map[string]any) (any, error) {
	op, ok := c.byID[id]
	if !ok {
		return nil, callErrorf(ErrInvalidInput, "unknown operation %q (use list_operations to discover valid ids)", id)
	}
	if c.readOnly && op.changesState() {
		return nil, callErrorf(ErrInvalidInput, "operation %q changes state and is not available on this read-only server", id)
	}
	if !c.visible(op) {
		return nil, callErrorf(ErrInvalidInput, "operation %q is experimental; opt in to %q before using it", id, op.Experimental)
	}
	validated, err := validateArguments(op, args)
	if err != nil {
		return nil, &callError{err.Error(), ErrInvalidInput}
	}
	if deps == nil {
		return nil, fmt.Errorf("operation %q cannot run: dependencies are not configured", id)
	}
	// Verify the operation's backend is authenticated before dispatching.
	switch op.Backend {
	case "none":
		// No auth required (e.g. auth_status) — always callable.
	case "wts":
		// WTS is the hybrid router, which is built whenever any credential is
		// present — so presence alone does not imply a web session. Auth is the
		// authoritative signal.
		if deps.WTS == nil || !deps.Auth.WTS.Connected {
			return nil, callErrorf(tossclient.ErrNoSession, "operation %q needs a Toss web session; run `tossctl auth login`", id)
		}
	case "auto":
		// Served by the hybrid router (official first, WTS fallback), so either
		// credential is enough.
		if !deps.Auth.WTS.Connected && !deps.Auth.Official.Connected {
			return nil, callErrorf(tossclient.ErrNoSession, "operation %q needs either official Open API credentials (`tossctl openapi login`) or a Toss web session (`tossctl auth login`)", id)
		}
		if deps.WTS == nil {
			return nil, fmt.Errorf("operation %q cannot run: no routed client was wired", id)
		}
	default: // official
		if deps.Client == nil {
			return nil, callErrorf(hybrid.ErrOfficialAccessRequired, "operation %q needs official Open API credentials; run `tossctl openapi login`", id)
		}
	}
	return op.handler(ctx, deps, validated)
}

// ErrInvalidInput marks a call that was refused because of what the caller
// passed, before any request was sent.
var ErrInvalidInput = errors.New("invalid input")

// callError keeps the message a caller reads while letting errors.Is see why
// the call was refused.
type callError struct {
	message string
	kind    error
}

func (e *callError) Error() string { return e.message }
func (e *callError) Unwrap() error { return e.kind }

// InvalidInputf is an error of kind ErrInvalidInput for a protocol adapter that
// refuses a call before it reaches Call.
func InvalidInputf(format string, args ...any) error {
	return callErrorf(ErrInvalidInput, format, args...)
}

func callErrorf(kind error, format string, args ...any) error {
	return &callError{fmt.Sprintf(format, args...), kind}
}

// validateArguments turns the JSON-shaped call payload into the exact Go value
// shapes handlers expect. Param is therefore the single source of truth for
// primitive types: handlers only own domain defaults and domain validation.
func validateArguments(op Operation, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}

	declared := make(map[string]Param, len(op.Params))
	for _, p := range op.Params {
		declared[p.Name] = p
	}

	unknown := ""
	for name := range args {
		if _, ok := declared[name]; !ok {
			if unknown == "" || name < unknown {
				unknown = name
			}
		}
	}
	if unknown != "" {
		return nil, fmt.Errorf("operation %q has unknown parameter %q", op.ID, unknown)
	}

	validated := make(map[string]any, len(args))
	var missing []string
	for _, p := range op.Params {
		value, ok := args[p.Name]
		if !ok {
			if p.Required {
				missing = append(missing, p.Name)
			}
			continue
		}
		normalized, err := normalizeArgument(p, value)
		if err != nil {
			return nil, err
		}
		validated[p.Name] = normalized
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("operation %q is missing required parameter(s): %s", op.ID, strings.Join(missing, ", "))
	}
	return validated, nil
}

func normalizeArgument(p Param, value any) (any, error) {
	switch p.Type {
	case "string":
		if s, ok := value.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("parameter %q must be a string", p.Name)
	case "integer":
		switch n := value.(type) {
		case int:
			return n, nil
		case json.Number:
			value, err := jsoninput.Int(n, strconv.IntSize)
			if err != nil {
				return nil, fmt.Errorf("parameter %q must be an integer", p.Name)
			}
			return int(value), nil
		case float64:
			limit := math.Ldexp(1, strconv.IntSize-1)
			if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < -limit || n >= limit {
				return nil, fmt.Errorf("parameter %q must be an integer", p.Name)
			}
			return int(n), nil
		default:
			return nil, fmt.Errorf("parameter %q must be an integer", p.Name)
		}
	case "number":
		switch n := value.(type) {
		case int:
			const maxExactFloat64Integer int64 = 1 << 53
			if int64(n) < -maxExactFloat64Integer || int64(n) > maxExactFloat64Integer {
				return nil, fmt.Errorf("parameter %q must be a number without integer precision loss", p.Name)
			}
			return float64(n), nil
		case json.Number:
			parsed, err := jsoninput.Float64(n)
			if errors.Is(err, jsoninput.ErrIntegerPrecisionLoss) {
				return nil, fmt.Errorf("parameter %q must be a number without integer precision loss", p.Name)
			}
			if err != nil {
				return nil, fmt.Errorf("parameter %q must be a number", p.Name)
			}
			return parsed, nil
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, fmt.Errorf("parameter %q must be a number", p.Name)
			}
			return n, nil
		default:
			return nil, fmt.Errorf("parameter %q must be a number", p.Name)
		}
	case "boolean":
		if b, ok := value.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("parameter %q must be a boolean", p.Name)
	case "string[]":
		switch values := value.(type) {
		case []string:
			return values, nil
		case []any:
			out := make([]string, len(values))
			for i, item := range values {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("parameter %q[%d] must be a string", p.Name, i)
				}
				out[i] = s
			}
			return out, nil
		default:
			return nil, fmt.Errorf("parameter %q must be an array of strings", p.Name)
		}
	default:
		return nil, fmt.Errorf("parameter %q has unsupported declared type %q", p.Name, p.Type)
	}
}

// requiredNames returns the names of the operation's required parameters.
func (o Operation) requiredNames() []string {
	var out []string
	for _, p := range o.Params {
		if p.Required {
			out = append(out, p.Name)
		}
	}
	return out
}

// RequiredNames returns the names of the operation's required parameters.
// Exported for protocol adapters (internal/mcp) that render schemas.
func (o Operation) RequiredNames() []string { return o.requiredNames() }

// ---------------------------------------------------------------------------
// Probe check helpers — shared with internal/monitor's remaining CLI-surface
// probes. The assertions are deliberately narrow: status + one critical JSON
// path, so Toss adding unrelated fields does not trip alerts.
// ---------------------------------------------------------------------------

// ExpectStatus reports a status-code mismatch. Response bodies are not
// embedded in the error so downstream alert payloads stay bounded.
// (moved verbatim from internal/monitor.)
func ExpectStatus(got, want int) error {
	if got == want {
		return nil
	}
	return fmt.Errorf("status %d (want %d)", got, want)
}

// ExpectPath walks a dotted JSON path (a.b.0.c) and asserts the value's type.
// Supported types: "string", "number", "bool", "object", "array", "null".
// Numeric segments index arrays; error messages never include response values.
// (moved verbatim from internal/monitor.)
func ExpectPath(body []byte, path, wantType string) error {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Errorf("decode body: %v", err)
	}
	current := v
	for _, segment := range strings.Split(path, ".") {
		// A numeric segment indexes an array. Endpoints that return a bare list
		// (crypto-prices, and others like it) otherwise can only be checked down
		// to "result is an array" — which an empty array passes, so a probe
		// couldn't tell a working call from one that matched nothing.
		if idx, err := strconv.Atoi(segment); err == nil {
			arr, ok := current.([]any)
			if !ok {
				return fmt.Errorf("path %q: expected array at %q, got %s", path, segment, jsonTypeOf(current))
			}
			if idx < 0 || idx >= len(arr) {
				return fmt.Errorf("path %q: index %d out of range (len %d)", path, idx, len(arr))
			}
			current = arr[idx]
			continue
		}
		obj, ok := current.(map[string]any)
		if !ok {
			return fmt.Errorf("path %q: expected object at %q, got %s", path, segment, jsonTypeOf(current))
		}
		next, found := obj[segment]
		if !found {
			return fmt.Errorf("path %q: key %q missing", path, segment)
		}
		current = next
	}
	got := jsonTypeOf(current)
	if got != wantType {
		return fmt.Errorf("path %q: expected %s, got %s", path, wantType, got)
	}
	return nil
}

func jsonTypeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case float64:
		return "number"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "unknown"
}
