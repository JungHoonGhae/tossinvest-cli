package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/hiddenholding"
	"github.com/JungHoonGhae/tossinvest-cli/internal/history"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/jsoninput"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/openapiip"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/papertrading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/pricealert"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	watchlistservice "github.com/JungHoonGhae/tossinvest-cli/internal/watchlist"
)

// protocolVersion is the MCP protocol version this server defaults to when the
// client does not specify one during initialize.
const protocolVersion = "2025-06-18"

// Server is a minimal stdio MCP server exposing the catalog tool surface over
// an authenticated official.Client.
//
// ponytail: the MCP stdio transport is newline-delimited JSON-RPC 2.0 with a
// tiny method set (initialize, tools/list, tools/call). It is hand-rolled here
// to avoid a new dependency for three tools; swap in an MCP SDK if the surface
// grows materially.
type Server struct {
	catalog *Catalog
	// deps is replaced, never modified, once the server runs: a call takes one
	// value and keeps it to the end. depsMu guards the pointer.
	depsMu       sync.Mutex
	deps         *Deps
	official     *official.Client
	name         string
	version      string
	instructions string
	// updateNotice, when set, is consulted after each call_operation; a
	// non-empty text is appended to that result as one more text block.
	updateNotice func(context.Context) string
	readOnly     bool
	// beforeCall, when set, runs before each call_operation takes its backends.
	beforeCall func()
	// callObserver, when set, sees the outcome of each known operation. It must
	// not block.
	callObserver func(ops.Operation, error, time.Duration)
	// errorReporter, when set, classifies a failed tool call. See SetErrorReporter.
	errorReporter func(op *ops.Operation, args map[string]any, err error) any
}

// Services are stateful workflows assembled by the process composition root.
// Keeping construction outside the transport makes network policy and test
// doubles explicit instead of hiding them in NewServer.
type Services struct {
	History        *history.Service
	Trading        *trading.Service
	OpenAPIIP      *openapiip.Service
	PriceAlerts    *pricealert.Service
	HiddenHoldings *hiddenholding.Service
	Watchlists     *watchlistservice.Service
	Paper          *papertrading.Service
	Experiments    []string
}

// baseInstructions is returned in the initialize response so the host/model
// knows how to drive the 3-tool catalog and which auth each backend needs.
const baseInstructions = "Toss Securities via a 3-tool catalog. Call list_operations first " +
	"(optionally with a query) to find an operation id, then describe_operation for its parameter " +
	"schema, then call_operation to run it. Operations with backend \"wts\" need a Toss web session " +
	"(`tossctl auth login`, picked up on the next call without a restart); those with backend \"auto\" work with either credential (official first, " +
	"web-session fallback); backend \"none\" is local and needs no credentials; the rest need official Open API credentials (`tossctl openapi login`). " +
	"Use portfolio_briefing to combine holdings-related reads, or history_list/history_positions/history_transactions/history_compare for offline observations. history_sync previews an explicit local append and requires fresh execute/confirm to save. call_operation accepts optional fields to select result JSON paths before size limits. " +
	"Every write returns a preview. Live and preference writes require execute + confirm token. Inspect mutation policy before execution: it declares risk, " +
	"reversibility, opt-in, irreversible-acknowledgement, and verification requirements. Order writes additionally require trading config opt-in; " +
	"non-trading settings writes use the same two-step confirmation boundary, and destructive writes may require acknowledge_irreversible=true. " +
	"Operation domain describes the product area; backend describes the credential channel. A missing web UI does not make an API unavailable, " +
	"but general Banking/MyData mobile APIs are not callable through the current WTS connector because their app session and cipher envelope are not implemented."

// NewServer constructs a Server over the given backends. official serves the
// official-only Open API operations (and, via tradingSvc, gated order
// mutations); routed is the hybrid router that serves the WTS reads and the
// "auto" reads, giving agents the same official→WTS fallback the CLI has.
//
// official may be nil when its credentials are absent. routed is expected to
// be non-nil whenever any credential is present; because it is built even
// without a web session, Catalog.Call gates WTS operations on the auth
// snapshot (see SetAuthStatus) rather than on nilness. Operations whose
// backend is unavailable return a clear "run login" error. Services.Trading
// must use an OfficialBroker so order writes never touch a WTS session.
func NewServer(official *official.Client, routed *hybrid.Client, services Services, name, version string) *Server {
	instructions := baseInstructions
	if len(services.Experiments) > 0 {
		instructions += " Enabled experimental operations are labeled experimental in discovery and may change without notice. Isolated paper writes declare simulation_execute and need execute=true without a live confirmation token."
	}
	return &Server{
		catalog:      NewCatalog(services.Experiments...),
		deps:         newDeps(official, routed, services),
		official:     official,
		name:         name,
		version:      version,
		instructions: instructions,
	}
}

func newDeps(official *official.Client, routed *hybrid.Client, services Services) *Deps {
	return &Deps{
		History: services.History,
		Client:  official, WTS: routed, Trading: services.Trading,
		OpenAPIIP: services.OpenAPIIP, PriceAlerts: services.PriceAlerts,
		HiddenHoldings: services.HiddenHoldings,
		Watchlists:     services.Watchlists,
		Paper:          services.Paper,
	}
}

// readOnlyInstructions replaces baseInstructions on a read-only server.
const readOnlyInstructions = "Read-only access to Toss Securities via a 3-tool catalog. Call list_operations first " +
	"(optionally with a query) to find an operation id, then describe_operation for its parameter " +
	"schema, then call_operation to run it. call_operation accepts optional fields to select result JSON paths before size limits. " +
	"Orders, settings changes, and every other state-changing operation are unavailable here, previews included; " +
	"the user must run them on the computer where tossctl is installed. If an operation reports missing credentials, " +
	"the user must log in on that computer; a web session (`tossctl auth login`) works on the next call, " +
	"while official Open API credentials need this server restarted."

// NewReadOnlyServer is NewServer restricted to operations that do not change
// state. It is the only kind of server ListenAndServeHTTP accepts.
func NewReadOnlyServer(official *official.Client, routed *hybrid.Client, services Services, name, version string) *Server {
	services.Trading = nil // no read needs it, so nothing here can reach a broker
	s := NewServer(official, routed, services, name, version)
	s.catalog = s.catalog.ReadOnly()
	s.instructions = readOnlyInstructions
	s.readOnly = true
	return s
}

// SetAuthStatus records the read-only auth snapshot returned by the auth_status
// operation (connected + expiry per backend; no secrets).
func (s *Server) SetAuthStatus(a AuthStatus) {
	s.depsMu.Lock()
	defer s.depsMu.Unlock()
	deps := *s.deps
	deps.Auth = a
	s.deps = &deps
}

// SetBackends replaces everything bound to a web session at once. Calls already
// running finish on the previous backends. The official client, the catalog, and
// its experiments stay as constructed.
func (s *Server) SetBackends(routed *hybrid.Client, services Services, auth AuthStatus) {
	if s.readOnly {
		services.Trading = nil
	}
	deps := newDeps(s.official, routed, services)
	deps.Auth = auth
	s.depsMu.Lock()
	defer s.depsMu.Unlock()
	s.deps = deps
}

// SetBeforeCall installs a hook that runs before each call_operation takes its
// backends, so it may call SetBackends or SetAuthStatus for that same call.
func (s *Server) SetBeforeCall(fn func()) {
	s.beforeCall = fn
}

func (s *Server) callDeps() *Deps {
	if s.beforeCall != nil {
		s.beforeCall()
	}
	s.depsMu.Lock()
	defer s.depsMu.Unlock()
	return s.deps
}

// AppendInstructions adds a line to the initialize `instructions` text (e.g. an
// "update available" notice). No-op for empty text.
func (s *Server) AppendInstructions(text string) {
	if text == "" {
		return
	}
	s.instructions += "\n\n" + text
}

// SetUpdateNotice installs the per-call "update available" check. MCP servers
// run for days, so the initialize instructions alone miss releases published
// while the server is up; the agent relays the appended text to the user.
func (s *Server) SetUpdateNotice(fn func(context.Context) string) {
	s.updateNotice = fn
}

// SetCallObserver installs a hook that receives the outcome of every call to an
// operation in the catalog, without its arguments or result.
func (s *Server) SetCallObserver(fn func(ops.Operation, error, time.Duration)) {
	s.callObserver = fn
}

// SetErrorReporter installs the classification that accompanies the plain error
// message of a failed tool call. It returns a JSON object; op is nil when the
// call never reached an operation.
func (s *Server) SetErrorReporter(fn func(op *ops.Operation, args map[string]any, err error) any) {
	s.errorReporter = fn
}

// withNotice appends text as an extra content block of a tool result.
func withNotice(res any, text string) any {
	m, ok := res.(map[string]any)
	if !ok || text == "" {
		return res
	}
	content, ok := m["content"].([]map[string]any)
	if !ok {
		return res
	}
	m["content"] = append(content, map[string]any{"type": "text", "text": text})
	return m
}

// --- JSON-RPC 2.0 wire types ------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // absent => notification
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

// maxLineBytes caps a single newline-delimited frame. Tool results leaving
// this server are capped at 30KB and requests are small parameter objects, so
// anything bigger is a buggy or hostile host; the frame is rejected instead
// of buffering it unboundedly.
const maxLineBytes = 1 << 20

// Serve reads newline-delimited JSON-RPC messages from in and writes responses
// to out until in reaches EOF (the host closing stdin is the shutdown signal;
// a cancelled context is also honored between frames).
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	enc := json.NewEncoder(out) // Encode appends '\n', giving newline framing.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, tooLong, readErr := readFrame(r)
		if tooLong {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeParseError, Message: "frame exceeds size limit"}}); err != nil {
				return err
			}
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if resp, ok := s.handle(ctx, trimmed); ok {
				if err := enc.Encode(resp); err != nil {
					return err
				}
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// readFrame reads one '\n'-terminated line of at most maxLineBytes (excluding
// the terminator). A longer line is consumed chunk by chunk and discarded, so
// memory stays bounded by maxLineBytes plus the bufio buffer; it reports tooLong.
func readFrame(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
			if len(bytes.TrimRight(line, "\r\n")) > maxLineBytes {
				line, tooLong = nil, true
			}
		}
		if err != bufio.ErrBufferFull {
			return line, tooLong, err
		}
	}
}

// handle processes one raw JSON-RPC message. It returns (response, true) for
// requests and (_, false) for notifications, which take no response.
//
// A frame without an id is a notification: it is ignored BEFORE dispatch, so
// a host (or an injected prompt) can never fire a tool — especially a gated
// mutation — without asking for, and receiving, a response.
func (s *Server) handle(ctx context.Context, raw []byte) (resp rpcResponse, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			resp = rpcResponse{JSONRPC: "2.0", ID: rawID(raw), Error: &rpcError{Code: codeInternalError, Message: fmt.Sprintf("internal error: %v", r)}}
			ok = true
		}
	}()
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		// Answer instead of dropping the frame and leaving the host hanging.
		// Valid JSON of the wrong shape (batch array, non-string method) is
		// -32600; only unparseable bytes are -32700 (null id per JSON-RPC 2.0).
		if json.Valid(raw) {
			return rpcResponse{JSONRPC: "2.0", ID: rawID(raw), Error: &rpcError{Code: codeInvalidRequest, Message: "invalid request"}}, true
		}
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeParseError, Message: "parse error"}}, true
	}
	if len(req.ID) == 0 {
		return rpcResponse{}, false
	}
	result, rerr := s.dispatch(ctx, req.Method, req.Params)
	resp = rpcResponse{JSONRPC: "2.0", ID: req.ID}
	if rerr != nil {
		resp.Error = rerr
	} else {
		resp.Result = result
	}
	return resp, true
}

// rawID recovers the id of a frame that failed full parsing (for the panic
// path): best-effort extraction, nil when the frame carries no usable id.
func rawID(raw []byte) json.RawMessage {
	var probe struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil
	}
	return probe.ID
}

// dispatch routes a method to its handler, returning either a result or an error.
func (s *Server) dispatch(ctx context.Context, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return s.handleInitialize(params), nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil // notifications: ignored
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return s.handleToolsList(), nil
	case "tools/call":
		return s.handleToolsCall(ctx, params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + method}
	}
}

func (s *Server) handleInitialize(params json.RawMessage) any {
	// Echo the client's requested protocol version when present.
	version := protocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 && json.Unmarshal(params, &p) == nil && p.ProtocolVersion != "" {
		version = p.ProtocolVersion
	}
	res := map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": s.name, "version": s.version},
	}
	if s.instructions != "" {
		res["instructions"] = s.instructions
	}
	return res
}

// --- tools ------------------------------------------------------------------

type toolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"inputSchema"`
}

func (s *Server) handleToolsList() any {
	obj := func(props map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	tools := []toolDef{
		{
			Name:        "list_operations",
			Description: "List available Toss operations — the official Open API plus WTS reads and safely gated writes. Each compact item shows id, execution environment, experimental gate, category, summary, write flag, backend, and required parameter names. Method, path, product domain, full parameters, notes on reading the result, and mutation policy live in describe_operation; always describe a write before calling it. Optionally filter with a query in Korean or English. Call this first to discover operation ids.",
			InputSchema: obj(map[string]any{
				"query": map[string]any{"type": "string", "description": "words to look for, Korean or English, e.g. \"dividend\" or \"관심종목\"; every word must match, in any order"},
				"limit": map[string]any{"type": "integer", "description": "max results (default 200)"},
			}),
		},
		{
			Name:        "describe_operation",
			Description: "Get the full parameter schema and usage notes for one operation id (from list_operations).",
			InputSchema: obj(map[string]any{
				"operation": map[string]any{"type": "string", "description": "operation id"},
			}, "operation"),
		},
		{
			Name:        "call_operation",
			Description: "Call a Toss Securities operation by id with its parameters. WTS operations (backend \"wts\") need a web session (`tossctl auth login`); official operations need official credentials (`tossctl openapi login`). Every write previews by default. Live-order and preference writes require execute=true plus confirm=<token>; isolated paper writes declare simulation_execute and require execute=true without a confirmation token. A paper execution never authorizes a live order. Read the operation's mutation policy first: financial writes require config opt-in and irreversible writes may additionally require acknowledge_irreversible=true. Every write declares its verification or unknown-outcome policy: WTS preference and supported paper writes re-read state, while official order transport errors require state inspection before retrying. On failure structuredContent.error has code, retryable, and next: retry only when retryable is true, otherwise follow next.",
			InputSchema: obj(map[string]any{
				"operation": map[string]any{"type": "string", "description": "operation id"},
				"params":    map[string]any{"type": "object", "description": "operation parameters (see describe_operation)"},
				"fields":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional output JSON field paths, e.g. positions.symbol; arrays keep their shape. Missing fields are omitted. Applied before result size limits; does not change the API request."},
			}, "operation"),
		},
	}
	if s.readOnly {
		tools[0].Description = "List available read-only Toss Securities operations. Each compact item shows id, category, summary, backend, and required parameter names. Optionally filter with a query in Korean or English. Call this first to discover operation ids."
		tools[2].Description = "Call a read-only Toss Securities operation by id with its parameters. State-changing operations are refused. On failure structuredContent.error has code, retryable, and next: retry only when retryable is true, otherwise follow next."
	}
	return map[string]any{"tools": tools}
}

// maxResultBytes caps the JSON text a single tools/call result may carry. Some
// reads (news_briefing, sectors) return tens of thousands of characters, which
// blows the MCP client's token budget — the client then drops the whole result,
// so the model gets nothing. Trimming to a cap beats returning nothing.
const maxResultBytes = 30000

// toolResult builds an MCP tools/call result carrying JSON-encoded text content.
//
// ponytail: the size cap lives here because every tool (list/describe/call)
// routes through this one function; per-operation limits would repeat the guard
// once per handler. Bump maxResultBytes or add per-op paging if a caller needs
// the full payload.
func toolResult(payload any, isError bool) (any, *rpcError) {
	text, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "encoding result: " + err.Error()}
	}
	if len(text) > maxResultBytes {
		// Indentation is about a third of a list's bytes; spend them on rows.
		return compactToolResult(payload, isError)
	}
	return textResult(text, isError), nil
}

func textResult(text []byte, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(text)}},
		"isError": isError,
	}
}

// --- result size cap ---------------------------------------------------------

const (
	// omittedKey marks the placeholder element shrinkToCap appends to a trimmed
	// array, so a truncated list can never be mistaken for a complete one.
	omittedKey = "_omitted_items"
	// omittedResultKey marks a payload that cannot be reduced by dropping array
	// rows (for example one oversized scalar string).
	omittedResultKey = "_omitted_result"
)

// omittedAdvice follows a trimmed result once, as its own text block, so that a
// result with many trimmed arrays does not spend its budget repeating it.
const omittedAdvice = "This result is incomplete: see each _omitted_items marker. " +
	"If it is one page of a longer list, its next_cursor (or next page) starts after the omitted rows and would skip them: " +
	"repeat the same request with a smaller limit (or size/count) before moving on. " +
	"Otherwise narrow the request, select columns with 'fields', or use the CLI for the full list."

// omittedItems is a private in-memory marker so an upstream response whose
// last row happens to contain an `_omitted_items` field is never mistaken for
// a marker created by this transport. It still marshals to the documented JSON
// shape.
type omittedItems struct {
	Count int    `json:"_omitted_items"`
	Note  string `json:"_note"`
}

// shrinkToCap trims arrays in a decoded JSON value until its compact encoding
// fits maxResultBytes, keeping as many rows as fit and appending an explicit
// placeholder to every array it trims. When no array can be reduced, it replaces
// the payload with an explicit omission object so the transport limit remains an
// invariant.
func shrinkToCap(v any) any {
	holder := map[string]any{"v": v} // gives the root a setter
	size := func() int {
		text, err := json.Marshal(holder["v"])
		if err != nil {
			return 0 // unreachable: v was decoded from JSON
		}
		return len(text)
	}
	for {
		total := size()
		if total <= maxResultBytes {
			return holder["v"]
		}
		// Prefer arrays that can give up rows and still show one, so a single
		// oversized row sheds its nested rows before it is dropped whole.
		rows, key, set := largestSlice(holder, 2)
		if set == nil {
			rows, key, set = largestSlice(holder, 1)
		}
		if set == nil {
			return map[string]any{
				omittedResultKey:  true,
				"_original_bytes": total,
				"_note": fmt.Sprintf(
					"result omitted: payload exceeded the %d-byte MCP limit and contained no array rows that could be trimmed. Narrow the request or use the CLI for the full result.",
					maxResultBytes,
				),
			}
		}
		// Only chart candles (domain.Chart, oldest-first) drop from the front so
		// the newest bars survive. Every other array — calendars, news, the
		// newest-first indicator candles — keeps its head (status quo).
		fromFront := key == "candles" && ascendingByTime(rows)
		n := keepable(rows)
		// Keep sizes 1..fitting fit; none does when fitting is 0.
		fitting := sort.Search(n-1, func(i int) bool {
			set(trim(rows, i+1, fromFront))
			return size() > maxResultBytes
		})
		if fitting == 0 {
			// Halve rather than empty: the first row may still shrink, and other
			// big arrays should share the loss. A last single row goes (1/2 == 0).
			fitting = n / 2
		}
		set(trim(rows, fitting, fromFront))
	}
}

// largestSlice finds the array with the longest encoding among those holding at
// least minRows real elements. The setter is nil when there is none.
func largestSlice(v any, minRows int) (best []any, bestKey string, bestSet func(any)) {
	bestSize := 0
	walkSlices(v, "", nil, func(s []any, key string, set func(any)) {
		if keepable(s) < minRows {
			return
		}
		enc, err := json.Marshal(s)
		if err != nil || len(enc) <= bestSize {
			return
		}
		best, bestKey, bestSet, bestSize = s, key, set, len(enc)
	})
	return best, bestKey, bestSet
}

// keepable reports how many real (non-placeholder) elements an array holds.
func keepable(s []any) int {
	if n := len(s); n > 0 {
		if _, ok := s[n-1].(omittedItems); ok {
			return n - 1
		}
	}
	return len(s)
}

// trim returns a copy of s with only keep of its real elements, and records the
// total number dropped so far in a trailing placeholder.
//
// fromFront drops from the FRONT (oldest-first chart candles keep their newest
// bars); otherwise the tail is dropped. The placeholder stays trailing either
// way and still counts every dropped row.
func trim(s []any, keep int, fromFront bool) []any {
	n := keepable(s)
	dropped := n - keep
	if n < len(s) {
		dropped += s[len(s)-1].(omittedItems).Count
	}
	kept := s[:keep]
	if fromFront {
		kept = s[n-keep : n]
	}
	return append(slices.Clone(kept), omittedItems{
		Count: dropped,
		Note:  fmt.Sprintf("%d items omitted: result exceeded the %d-byte MCP limit and only %d fit.", dropped, maxResultBytes, keep),
	})
}

// ascendingByTime reports whether a candles array runs oldest-first: the first
// and last rows' `time` (domain.Candle, RFC3339) compare ascending. Anything
// unparseable, schemaless, or non-monotonic falls back to false (drop tail).
func ascendingByTime(s []any) bool {
	first, okFirst := edgeTime(s, true)
	last, okLast := edgeTime(s, false)
	return okFirst && okLast && first.Before(last)
}

// edgeTime finds the time of the first (front=true) or last time-bearing row,
// skipping omission markers and schemaless rows (at most a few probes per edge
// so a ragged head does not scan the whole array).
func edgeTime(s []any, front bool) (time.Time, bool) {
	probes := 0
	if front {
		for i := range s {
			if probes >= 3 {
				break
			}
			if t, ok := rowTime(s[i]); ok {
				return t, true
			}
			probes++
		}
		return time.Time{}, false
	}
	for i := len(s) - 1; i >= 0 && probes < 3; i-- {
		if t, ok := rowTime(s[i]); ok {
			return t, true
		}
		probes++
	}
	return time.Time{}, false
}

// rowTime extracts domain.Candle's RFC3339 `time` from one decoded row.
func rowTime(el any) (time.Time, bool) {
	m, ok := el.(map[string]any)
	if !ok {
		return time.Time{}, false
	}
	str, ok := m["time"].(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, str)
	return t, err == nil
}

// walkSlices visits every array in a decoded JSON value, passing its object key
// ("" for array elements and the root) and a setter that replaces it in its parent.
func walkSlices(v any, key string, set func(any), visit func([]any, string, func(any))) {
	switch t := v.(type) {
	case []any:
		if set != nil {
			visit(t, key, set)
		}
		for i := range t {
			walkSlices(t[i], "", func(nv any) { t[i] = nv }, visit)
		}
	case map[string]any:
		for k := range t {
			k := k
			walkSlices(t[k], k, func(nv any) { t[k] = nv }, visit)
		}
	}
}

// toolError builds an isError result whose first text block is the plain
// message. The classification follows as structuredContent and, as the MCP spec
// asks for clients that do not read that field, as the same JSON in a second
// text block.
func (s *Server) toolError(op *ops.Operation, args map[string]any, err error) (any, *rpcError) {
	res := textResult([]byte(err.Error()), true)
	if s.errorReporter == nil {
		return res, nil
	}
	report := map[string]any{"error": s.errorReporter(op, args, err)}
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false) // messages contain <placeholders>
	if enc.Encode(report) != nil {
		return res, nil
	}
	res["structuredContent"] = report
	return withNotice(res, strings.TrimSpace(text.String())), nil
}

func (s *Server) handleToolsCall(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var call struct {
		Name      string `json:"name"`
		Arguments struct {
			Query     json.RawMessage `json:"query"`
			Limit     json.RawMessage `json:"limit"`
			Operation string          `json:"operation"`
			Params    json.RawMessage `json:"params"`
			Fields    []string        `json:"fields"`
		} `json:"arguments"`
	}
	if len(params) > 0 {
		if err := jsoninput.Decode(params, &call); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "invalid tools/call params: " + err.Error()}
		}
	}
	switch call.Name {
	case "list_operations":
		query := ""
		if len(call.Arguments.Query) > 0 {
			var decoded any
			if err := jsoninput.Decode(call.Arguments.Query, &decoded); err != nil {
				return nil, &rpcError{Code: codeInvalidParams, Message: "list_operations 'query' must be a string: " + err.Error()}
			}
			value, ok := decoded.(string)
			if !ok {
				return nil, &rpcError{Code: codeInvalidParams, Message: "list_operations 'query' must be a string"}
			}
			query = value
		}
		limit := 0
		if len(call.Arguments.Limit) > 0 {
			var decoded any
			if err := jsoninput.Decode(call.Arguments.Limit, &decoded); err != nil {
				return nil, &rpcError{Code: codeInvalidParams, Message: "list_operations 'limit' must be an integer: " + err.Error()}
			}
			number, ok := decoded.(json.Number)
			if !ok {
				return nil, &rpcError{Code: codeInvalidParams, Message: "list_operations 'limit' must be an integer"}
			}
			value, err := jsoninput.Int(number, strconv.IntSize)
			if err != nil {
				return nil, &rpcError{Code: codeInvalidParams, Message: "list_operations 'limit' must be an integer: " + err.Error()}
			}
			limit = int(value)
		}
		return compactToolResult(s.listOperationsPayload(query, limit), false)
	case "describe_operation":
		id := call.Arguments.Operation
		if id == "" {
			return s.toolError(nil, nil, ops.InvalidInputf("describe_operation requires the 'operation' parameter"))
		}
		op, ok := s.catalog.Get(id)
		if !ok {
			return s.toolError(nil, nil, ops.InvalidInputf("unknown operation %q (use list_operations)", id))
		}
		return toolResult(op, false)
	case "call_operation":
		if err := (output.JSONOptions{Fields: call.Arguments.Fields}).Validate(); err != nil {
			return s.toolError(nil, nil, ops.InvalidInputf("%s", err))
		}
		id := call.Arguments.Operation
		if id == "" {
			return s.toolError(nil, nil, ops.InvalidInputf("call_operation requires the 'operation' parameter"))
		}
		var opArgs map[string]any
		if len(call.Arguments.Params) > 0 {
			if err := jsoninput.Decode(call.Arguments.Params, &opArgs); err != nil {
				return s.toolError(nil, nil, ops.InvalidInputf("call_operation 'params' must be a JSON object: %s", err.Error()))
			}
			if opArgs == nil {
				return s.toolError(nil, nil, ops.InvalidInputf("call_operation 'params' must be a JSON object: got null"))
			}
		}
		deps := s.callDeps()
		begin := time.Now()
		result, err := s.catalog.Call(ctx, deps, id, opArgs)
		var op *ops.Operation
		if known, ok := s.catalog.Get(id); ok {
			op = &known
			if s.callObserver != nil {
				s.callObserver(known, err, time.Since(begin))
			}
		}
		if err != nil {
			return s.toolError(op, opArgs, err)
		}
		notice := ops.Notice(result)
		result, err = output.Project(result, call.Arguments.Fields)
		if err != nil {
			return s.toolError(op, opArgs, err)
		}
		res, rerr := toolResult(result, false)
		res = withNotice(res, notice)
		if rerr == nil && s.updateNotice != nil {
			res = withNotice(res, s.updateNotice(ctx))
		}
		return res, rerr
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "unknown tool: " + call.Name}
	}
}

func (s *Server) listOperationsPayload(query string, limit int) any {
	// Nearly every operation is in the securities domain, so the index leaves it
	// to describe_operation. The outer Domain hides the embedded one.
	type item struct {
		ops.OperationListItem
		Domain string `json:"domain,omitempty"`
	}
	found := s.catalog.ListItems(query, limit)
	items := make([]item, len(found))
	for i := range found {
		items[i].OperationListItem = found[i]
	}
	return map[string]any{"count": len(items), "operations": items}
}

// compactToolResult encodes without indentation and trims whatever still exceeds
// the cap. The discovery index always uses it, so routing summaries stay whole;
// other results use it once their indented form is too big.
func compactToolResult(payload any, isError bool) (any, *rpcError) {
	text, err := json.Marshal(payload)
	if err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "encoding result: " + err.Error()}
	}
	advice := ""
	if len(text) > maxResultBytes {
		var v any
		if jsoninput.Decode(text, &v) == nil {
			if trimmed, terr := json.Marshal(shrinkToCap(v)); terr == nil {
				text = trimmed
				if bytes.Contains(text, []byte(omittedKey)) {
					advice = omittedAdvice
				}
			}
		}
	}
	return withNotice(textResult(text, isError), advice), nil
}
