package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"syscall"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hiddenholding"
	"github.com/JungHoonGhae/tossinvest-cli/internal/history"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/openapiip"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderlineage"
	"github.com/JungHoonGhae/tossinvest-cli/internal/papertrading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/pricealert"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/version"
	watchlistservice "github.com/JungHoonGhae/tossinvest-cli/internal/watchlist"
	"github.com/spf13/cobra"
)

func mcpOfficialBackends(cfg config.File, creds *official.Credentials, tokenFile, lineageFile string, prefer routing.Preference) (*official.Client, *trading.Service) {
	if creds == nil || !cfg.OpenAPI.Enabled || prefer == routing.WTS {
		return nil, nil
	}
	officialClient := official.New(*creds, tokenFile, official.WithAccountSeq(cfg.OpenAPI.AccountSeq))
	tradingSvc := trading.NewService(cfg.Trading, mcp.OfficialBroker{Client: officialClient}).
		WithLineage(orderlineage.NewService(lineageFile))
	return officialClient, tradingSvc
}

// mcpSessions keeps a running MCP server on the web session currently stored on
// disk, so logging in, switching accounts, and logging out need no restart.
type mcpSessions struct {
	store *session.FileStore
	log   io.Writer
	build func(*session.Session) (*hybrid.Client, mcp.Services)
	auth  func(*session.Session) mcp.AuthStatus

	mu      sync.Mutex
	current *session.Session // nil: not logged in
	lastErr string
}

// refresh runs before every call. Calls that already started keep the backends
// they took from the server.
func (m *mcpSessions) refresh(server *mcp.Server) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.load()
	if !reflect.DeepEqual(sess, m.current) {
		routed, services := m.build(sess)
		server.SetBackends(routed, services, m.auth(sess))
		m.current = sess
		return
	}
	// Same session, but it may have expired since the last call.
	server.SetAuthStatus(m.auth(sess))
}

func (m *mcpSessions) loggedIn() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current != nil
}

// load reads the stored session, or returns nil when there is no usable one. An
// unreadable file may be caught mid-write, so it gets a moment to settle; after
// that it counts as logged out rather than keeping the previous session alive,
// because nothing says that session is still the one the user wants.
func (m *mcpSessions) load() *session.Session {
	sess, err := m.store.Load(context.Background())
	for range 6 {
		if err == nil || errors.Is(err, session.ErrNoSession) {
			break
		}
		time.Sleep(50 * time.Millisecond)
		sess, err = m.store.Load(context.Background())
	}
	message := ""
	if err != nil && !errors.Is(err, session.ErrNoSession) {
		message = err.Error()
	}
	if message != "" && message != m.lastErr {
		fmt.Fprintf(m.log, "warning: ignoring unreadable web session file: %s\n", message)
	}
	m.lastErr = message
	if err != nil || (len(sess.Cookies) == 0 && len(sess.Headers) == 0) {
		return nil
	}
	return sess
}

// newMCPCmd builds the `tossctl mcp` command: a stdio Model Context Protocol
// server exposing official, WTS, and enabled experimental operations through a catalog tool surface
// (list_operations / describe_operation / call_operation).
//
// It speaks JSON-RPC 2.0 over stdin/stdout and is meant to be launched by an
// MCP host (Claude Code, Claude Desktop, Codex, etc.), not run interactively.
//
// With --http it serves the read-only part of the catalog over Streamable HTTP
// on 127.0.0.1 instead, for a tunnel of the user's choice to expose.
func newMCPCmd(opts *rootOptions) *cobra.Command {
	var serveHTTP bool
	var httpOpts mcp.HTTPOptions
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run a stdio MCP server over the Toss official Open API + WTS (catalog surface)",
		Long: "Run a Model Context Protocol server on stdin/stdout that exposes Toss " +
			"Securities as a catalog of operations. Configure it in an MCP host as the " +
			"command `tossctl mcp`. It covers the official Open API (reads plus gated " +
			"order place/cancel/modify) and, when a web session is present, the WTS-only " +
			"reads (rankings, flows, AI signals, screener, sectors, earnings, briefing, " +
			"community, dividends, Prime, transactions), plus safely gated account-setting " +
			"writes. Opted-in paper-trading operations are labeled experimental and target " +
			"only the isolated paper environment. Every write publishes its risk, reversibility, " +
			"approval, and verification policy. Live order mutations follow the same config " +
			"gate and execute/confirm flow as `tossctl order` and use the official " +
			"API only (no WTS). Local history and catalog discovery work without credentials. Remote operations need `tossctl openapi login` " +
			"(official) and/or `tossctl auth login` (WTS web session).\n\n" +
			"--http serves the same catalog over Streamable HTTP on 127.0.0.1 instead of stdio, " +
			"for use from another device through a tunnel you choose. It is read-only regardless of " +
			"the trading config and requires a bearer token in the " + mcpTokenEnv + " environment variable.",
		Annotations:  map[string]string{"source": "both"},
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			newServer := mcp.NewServer
			if serveHTTP {
				token, err := takeMCPToken()
				if err != nil {
					return err
				}
				if httpOpts.Port < 0 || httpOpts.Port > 65535 {
					return fmt.Errorf("--port must be between 0 and 65535")
				}
				httpOpts.Token = token
				newServer = mcp.NewReadOnlyServer
			} else {
				for _, name := range []string{"port", "allow-host", "allow-origin"} {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("--%s requires --http", name)
					}
				}
			}

			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			prefer, err := resolveBackend(cfg.OpenAPI, opts.backend)
			if err != nil {
				return err
			}

			// Official Open API client (optional): serves official reads + order
			// writes when credentials are present.
			credFile, tokenFile, err := resolveOpenAPIPaths(opts)
			if err != nil {
				return err
			}
			creds, err := official.LoadCredentials(os.Getenv, credFile)
			if err != nil {
				return err
			}
			// Only the effective routing policy may enable official reads and
			// order writes. A saved credential must not bypass openapi.enabled=false
			// or an explicit --backend wts pin.
			officialClient, tradingSvc := mcpOfficialBackends(
				cfg, creds, tokenFile, resolveLineageFile(opts), prefer,
			)

			historyFile, err := historyPath(opts)
			if err != nil {
				return err
			}
			sessions := &mcpSessions{
				store: session.NewFileStore(resolveSessionFile(opts)),
				log:   cmd.ErrOrStderr(),
				// Everything that holds a web session is rebuilt together, so no
				// client, cache, or service outlives the session it came from.
				// Trading settings and official credentials keep their startup values.
				build: func(sess *session.Session) (*hybrid.Client, mcp.Services) {
					// hybrid embeds the WTS client, so it needs a non-nil one even
					// without a session; that one is never reached, because Catalog.Call
					// gates WTS operations on the auth snapshot.
					wts := tossclient.New(tossclient.Config{Session: sess, TradingPolicy: cfg.Trading})
					// The same official→WTS fallback the CLI applies, so agents and
					// humans resolve a read the same way.
					routed := hybrid.New(wts, officialClient,
						hybrid.Policy{Prefer: prefer, Fallback: cfg.OpenAPI.Fallback}, os.Stderr)
					services := mcp.Services{
						History:        history.New(historyFile, wts),
						PriceAlerts:    pricealert.NewService(routed),
						HiddenHoldings: hiddenholding.NewService(routed),
						Watchlists:     watchlistservice.NewService(routed),
						Paper:          papertrading.NewService(routed),
						Experiments:    enabledExperiments(cfg),
					}
					if tradingSvc != nil {
						svc := *tradingSvc // a running call keeps its own broker
						services.Trading = svc.WithConditionalBroker(routed).WithStrategyBroker(routed)
					}
					if sess != nil {
						services.OpenAPIIP = openapiip.NewService(routed, openapiip.NewHTTPResolver(nil, ""))
					}
					return routed, services
				},
				auth: func(sess *session.Session) mcp.AuthStatus {
					return authSnapshot(sess, officialClient, tokenFile)
				},
			}
			sess := sessions.load()
			routed, services := sessions.build(sess)
			server := newServer(officialClient, routed, services, "tossinvest-cli", version.Current().Version)
			sessions.current = sess
			// Read-only auth snapshot for the auth_status operation (no secrets —
			// only connected flags + expiry timestamps).
			server.SetAuthStatus(sessions.auth(sess))
			server.SetBeforeCall(func() { sessions.refresh(server) })

			server.SetErrorReporter(reportOperationFailure)

			if configDir, ok := telemetryConfigDir(cmd.Root()); ok {
				server.SetCallObserver(mcpTelemetry(configDir))
			}

			// MCP-only users never see the CLI's stderr update notices, so surface
			// "update available" through the initialize `instructions` and, for a
			// release published while this long-running server is up, on a later
			// tool result (the agent relays it). Honors update_check.enabled;
			// bounded and cached; a network failure is silent.
			// Nothing is checked until some credential is connected, which a login
			// may do later.
			if checker := newUpdateChecker(opts); checker != nil {
				cur := version.Current().Version
				notifier := newMCPUpdateNotifier(checker, cur, updateActionHint(cur))
				if officialClient != nil || sess != nil {
					checkCtx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
					server.AppendInstructions(notifier.startup(checkCtx))
					cancel()
				}
				server.SetUpdateNotice(func(ctx context.Context) string {
					if officialClient == nil && !sessions.loggedIn() {
						return ""
					}
					return notifier.perCall(ctx)
				})
			}

			if serveHTTP {
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				return server.ListenAndServeHTTP(ctx, httpOpts, func(endpoint string) {
					fmt.Fprintf(cmd.ErrOrStderr(), "MCP server (read-only) listening on %s\n", endpoint)
				})
			}

			// Serve blocks until stdin reaches EOF (host closed the pipe).
			return server.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&serveHTTP, "http", false, "Serve read-only operations over Streamable HTTP on 127.0.0.1 instead of stdio (requires "+mcpTokenEnv+")")
	cmd.Flags().IntVar(&httpOpts.Port, "port", 8765, "Port for --http (0 picks a free port)")
	cmd.Flags().StringSliceVar(&httpOpts.AllowedHosts, "allow-host", nil, "Additional hostname accepted in the Host header with --http, e.g. your tunnel's hostname")
	cmd.Flags().StringSliceVar(&httpOpts.AllowedOrigins, "allow-origin", nil, "Origin accepted with --http, e.g. https://app.example.com (default: refuse requests carrying an Origin header)")
	return cmd
}

// mcpTokenEnv holds the bearer token for `tossctl mcp --http`. There is no
// flag for it: arguments are visible to other users and kept in shell history.
const mcpTokenEnv = "TOSSCTL_MCP_TOKEN"

// takeMCPToken reads the token and removes it from the environment so child
// processes do not inherit it.
func takeMCPToken() (string, error) {
	token := os.Getenv(mcpTokenEnv)
	_ = os.Unsetenv(mcpTokenEnv)
	if token == "" {
		return "", fmt.Errorf("--http needs an access token: set %s to a random value of at least %d characters (e.g. from `openssl rand -hex 32`)", mcpTokenEnv, mcp.MinHTTPTokenLength)
	}
	if err := mcp.ValidateHTTPToken(token); err != nil {
		return "", fmt.Errorf("%s: %w", mcpTokenEnv, err)
	}
	return token, nil
}
