package mcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Streamable HTTP transport for read-only access from another device.
//
// It is stateless and answers each POST with one JSON body: the catalog never
// pushes messages, so sessions and SSE streams would have nothing to carry.
// Two protocol generations share the endpoint, as the specification allows:
// the current revision describes itself in every request's _meta, while older
// clients open with an initialize handshake.
const (
	httpPath       = "/mcp"
	httpListenHost = "127.0.0.1"

	modernVersion = "2026-07-28"

	metaPrefix          = "io.modelcontextprotocol/"
	metaVersionKey      = metaPrefix + "protocolVersion"
	metaCapabilitiesKey = metaPrefix + "clientCapabilities"

	codeHeaderMismatch     = -32020
	codeUnsupportedVersion = -32022

	// MinHTTPTokenLength rejects guessable tokens; `openssl rand -hex 32`
	// yields 64 characters.
	MinHTTPTokenLength = 32

	httpRequestTimeout = 60 * time.Second
	httpReadTimeout    = 15 * time.Second
	httpMaxHeaderBytes = 16 << 10
)

// legacyVersions are the handshake-based revisions served, newest first.
var legacyVersions = []string{"2025-11-25", "2025-06-18"}

func supportedVersions() []string { return append([]string{modernVersion}, legacyVersions...) }

// HTTPOptions configures the HTTP transport. The listen host is deliberately
// absent: exposing the server beyond this computer is the tunnel's job.
type HTTPOptions struct {
	Port           int      // 0 picks a free port
	Token          string   // bearer token, required
	AllowedHosts   []string // extra Host names besides loopback, e.g. a tunnel hostname
	AllowedOrigins []string // exact browser origins; requests with any other Origin are refused
}

type httpHandler struct {
	server    *Server
	tokenHash [sha256.Size]byte
	hosts     map[string]bool
	origins   map[string]bool
	timeout   time.Duration
	// slot runs one call at a time, as stdio does.
	slot chan struct{}
}

// ValidateHTTPToken reports why a token is unusable without repeating it.
func ValidateHTTPToken(token string) error {
	if len(token) < MinHTTPTokenLength {
		return fmt.Errorf("the MCP access token must be at least %d characters", MinHTTPTokenLength)
	}
	for _, r := range token {
		if r <= ' ' || r > '~' {
			return errors.New("the MCP access token may only contain printable ASCII characters without spaces")
		}
	}
	return nil
}

func newHTTPHandler(s *Server, opts HTTPOptions) (*httpHandler, error) {
	if !s.readOnly {
		return nil, errors.New("MCP over HTTP requires a read-only server")
	}
	if err := ValidateHTTPToken(opts.Token); err != nil {
		return nil, err
	}
	h := &httpHandler{
		server:    s,
		tokenHash: sha256.Sum256([]byte(opts.Token)),
		hosts:     map[string]bool{"127.0.0.1": true, "localhost": true},
		origins:   map[string]bool{},
		timeout:   httpRequestTimeout,
		slot:      make(chan struct{}, 1),
	}
	for _, host := range opts.AllowedHosts {
		u, err := url.Parse("https://" + host)
		if err != nil || host == "" || u.Host != host || u.Port() != "" || strings.ContainsAny(host, "*:") {
			return nil, fmt.Errorf("invalid allowed host %q: use a bare hostname such as mcp.example.com", host)
		}
		h.hosts[strings.ToLower(host)] = true
	}
	for _, origin := range opts.AllowedOrigins {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Contains(origin, "*") ||
			!strings.EqualFold(u.Scheme+"://"+u.Host, origin) {
			return nil, fmt.Errorf("invalid allowed origin %q: use scheme://host[:port] such as https://app.example.com", origin)
		}
		h.origins[strings.ToLower(origin)] = true
	}
	return h, nil
}

// ListenAndServeHTTP serves MCP on 127.0.0.1 until ctx is cancelled. ready,
// when set, receives the endpoint URL once the port is open.
func (s *Server) ListenAndServeHTTP(ctx context.Context, opts HTTPOptions, ready func(endpoint string)) error {
	h, err := newHTTPHandler(s, opts)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(httpListenHost, strconv.Itoa(opts.Port)))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:                      h,
		DisableGeneralOptionsHandler: true, // OPTIONS * must pass the same checks
		ReadHeaderTimeout:            5 * time.Second,
		ReadTimeout:                  httpReadTimeout,
		WriteTimeout:                 httpReadTimeout + httpRequestTimeout + 10*time.Second,
		IdleTimeout:                  60 * time.Second,
		MaxHeaderBytes:               httpMaxHeaderBytes,
	}
	if ready != nil {
		ready("http://" + ln.Addr().String() + httpPath)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(shutdownCtx) != nil {
			_ = srv.Close()
		}
		return nil
	}
}

func (h *httpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// Nothing about the server is revealed before these three checks pass.
	if !h.hostAllowed(r.Host) {
		http.Error(w, "host not allowed", http.StatusForbidden)
		return
	}
	for _, origin := range r.Header.Values("Origin") {
		if !h.origins[strings.ToLower(origin)] {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
	}
	if !h.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tossctl"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path != httpPath {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLineBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read request body", http.StatusBadRequest)
		return
	}
	// r.Context() also ends when the client disconnects, which cancels the call.
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	status, resp := h.respond(ctx, r.Header, body)
	if resp == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

// hostAllowed blocks DNS rebinding. The port is ignored because a local
// forwarder may listen on a different one.
func (h *httpHandler) hostAllowed(host string) bool {
	if name, port, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
		host = name
	}
	return h.hosts[strings.ToLower(host)]
}

func (h *httpHandler) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	// Hashing first keeps the comparison constant-time for any input length.
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], h.tokenHash[:]) == 1
}

// respond processes one JSON-RPC message. A nil response means no body.
func (h *httpHandler) respond(ctx context.Context, header http.Header, body []byte) (int, *rpcResponse) {
	fail := func(status int, id json.RawMessage, code int, message string, data any) (int, *rpcResponse) {
		return status, &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message, Data: data}}
	}
	if !json.Valid(body) {
		return fail(http.StatusBadRequest, nil, codeParseError, "parse error", nil)
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" || !validID(req.ID) {
		return fail(http.StatusBadRequest, nil, codeInvalidRequest, "invalid request", nil)
	}
	var params struct {
		Name string                     `json:"name"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return fail(http.StatusBadRequest, req.ID, codeInvalidParams, "invalid params", nil)
		}
	}
	unsupported := func(version string) (int, *rpcResponse) {
		return fail(http.StatusBadRequest, req.ID, codeUnsupportedVersion, "Unsupported protocol version",
			map[string]any{"supported": supportedVersions(), "requested": version})
	}
	mismatch := func(name string) (int, *rpcResponse) {
		return fail(http.StatusBadRequest, req.ID, codeHeaderMismatch, "Header mismatch: "+name+" is missing or does not match the request body", nil)
	}

	version, single := singleHeader(header, "MCP-Protocol-Version")
	rawMetaVersion, modern := params.Meta[metaVersionKey]
	if len(req.ID) == 0 {
		// Notifications never run anything, so only the version is checked.
		if !single {
			return mismatch("MCP-Protocol-Version")
		}
		if !slices.Contains(supportedVersions(), version) {
			return unsupported(version)
		}
		return http.StatusAccepted, nil
	}
	if !modern && req.Method == "initialize" {
		return h.initialize(ctx, body, req.Params)
	}
	if !single {
		return mismatch("MCP-Protocol-Version")
	}
	if !modern && version != modernVersion {
		if !slices.Contains(legacyVersions, version) {
			return unsupported(version)
		}
		resp, ok := h.call(ctx, req.Method, body)
		if !ok {
			return fail(http.StatusServiceUnavailable, req.ID, codeInternalError, "server busy", nil)
		}
		return http.StatusOK, resp
	}

	var metaVersion string
	if json.Unmarshal(rawMetaVersion, &metaVersion) != nil || metaVersion != version {
		return mismatch("MCP-Protocol-Version")
	}
	if version != modernVersion {
		return unsupported(version)
	}
	if method, ok := singleHeader(header, "Mcp-Method"); !ok || method != req.Method {
		return mismatch("Mcp-Method")
	}
	var capabilities map[string]json.RawMessage
	if json.Unmarshal(params.Meta[metaCapabilitiesKey], &capabilities) != nil || capabilities == nil {
		return fail(http.StatusBadRequest, req.ID, codeInvalidParams, "_meta."+metaCapabilitiesKey+" must be an object", nil)
	}
	var result map[string]any
	switch req.Method {
	case "server/discover":
		result = map[string]any{
			"supportedVersions": supportedVersions(),
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"instructions":      h.server.instructions,
		}
	case "tools/list", "tools/call":
		if req.Method == "tools/call" {
			if name, ok := singleHeader(header, "Mcp-Name"); !ok || decodeHeaderValue(name) != params.Name {
				return mismatch("Mcp-Name")
			}
		}
		resp, ok := h.call(ctx, req.Method, body)
		if !ok {
			return fail(http.StatusServiceUnavailable, req.ID, codeInternalError, "server busy", nil)
		}
		if resp.Error != nil {
			return http.StatusOK, resp
		}
		result = resp.Result.(map[string]any)
	default:
		return fail(http.StatusNotFound, req.ID, codeMethodNotFound, "Method not found", nil)
	}
	if req.Method != "tools/call" {
		// Not cached: restarting the server may change either answer.
		result["ttlMs"] = 0
		result["cacheScope"] = "private"
	}
	result["resultType"] = "complete"
	result["_meta"] = map[string]any{metaPrefix + "serverInfo": map[string]any{"name": h.server.name, "version": h.server.version}}
	return http.StatusOK, &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
}

// initialize answers a legacy handshake, offering the newest legacy revision
// when the requested one is not served.
func (h *httpHandler) initialize(ctx context.Context, body, params []byte) (int, *rpcResponse) {
	resp, _ := h.call(ctx, "initialize", body)
	if result, ok := resp.Result.(map[string]any); ok {
		var requested struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &requested)
		if !slices.Contains(legacyVersions, requested.ProtocolVersion) {
			result["protocolVersion"] = legacyVersions[0]
		}
	}
	return http.StatusOK, resp
}

// call runs a message through the same handler stdio uses. It reports false
// when an earlier tool call kept the slot until the deadline.
func (h *httpHandler) call(ctx context.Context, method string, body []byte) (*rpcResponse, bool) {
	if method == "tools/call" {
		select {
		case h.slot <- struct{}{}:
			defer func() { <-h.slot }()
		case <-ctx.Done():
			return nil, false
		}
	}
	resp, _ := h.server.handle(ctx, body)
	return &resp, true
}

// validID accepts an absent id (a notification), a string, or a number.
func validID(id json.RawMessage) bool {
	return len(id) == 0 || id[0] == '"' || id[0] == '-' || (id[0] >= '0' && id[0] <= '9')
}

func singleHeader(header http.Header, name string) (string, bool) {
	values := header.Values(name)
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

// decodeHeaderValue undoes the specification's =?base64?...?= wrapping. An
// undecodable value is returned as is and then fails the comparison.
func decodeHeaderValue(value string) string {
	if encoded, ok := strings.CutPrefix(value, "=?base64?"); ok {
		if encoded, ok = strings.CutSuffix(encoded, "?="); ok {
			if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
				return string(decoded)
			}
		}
	}
	return value
}
