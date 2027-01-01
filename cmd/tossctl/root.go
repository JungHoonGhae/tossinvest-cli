package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/auth"
	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/onboarding"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderlineage"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
	"github.com/JungHoonGhae/tossinvest-cli/internal/selfupdate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/tui"
	"github.com/JungHoonGhae/tossinvest-cli/internal/updatecheck"
	"github.com/JungHoonGhae/tossinvest-cli/internal/version"
	"github.com/spf13/cobra"
)

type rootOptions struct {
	outputFormat string
	fields       []string
	compact      bool
	configDir    string
	sessionFile  string
	backend      string // --backend flag: overrides cfg.OpenAPI.Prefer for this run
}

type appContext struct {
	format         output.Format
	paths          config.Paths
	config         config.File
	configService  *config.Service
	loginConfig    auth.LoginConfig
	authService    *auth.Service
	client         *hybrid.Client
	session        *session.Session
	tokenFile      string
	lineageService *orderlineage.Service
	tradingService *trading.Service
}

func newRootCmd() *cobra.Command {
	opts := &rootOptions{}

	cmd := &cobra.Command{
		Use:          "tossctl",
		Short:        i18n.T("root.short"),
		Long:         i18n.T("root.long"),
		SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if len(opts.fields) > 0 || opts.compact {
				for current := cmd; current != nil; current = current.Parent() {
					if current.Name() == "mcp" || current.Name() == "push" || current.Name() == "stream" {
						return invalidInputf("--fields and --compact apply to one-shot JSON output, not %s", current.Name())
					}
				}
				settings := output.JSONOptions{Fields: opts.fields, Compact: opts.compact}
				if err := settings.Validate(); err != nil {
					return invalidInput(err)
				}
				selectedFormat, parseErr := output.ParseFormat(opts.outputFormat)
				if parseErr != nil {
					return invalidInput(parseErr)
				}
				if cmd.Flags().Changed("output") && selectedFormat != output.FormatJSON {
					return invalidInputf("--fields and --compact require --output json")
				}
				opts.outputFormat = "json"
				cmd.SetOut(output.WithJSONOptions(cmd.OutOrStdout(), settings))
			}
			format, err := output.ParseFormat(opts.outputFormat)
			if err != nil {
				return invalidInput(err)
			}
			if cmd.Parent() != nil && cmd.Parent().Name() == "history" && cmd.Name() != "sync" {
				opts.outputFormat = string(format)
				return nil
			}
			if feature := commandExperiment(cmd); feature != "" {
				enabled, err := experimentEnabled(opts, feature)
				if err != nil {
					return err
				}
				if !enabled {
					return experimentalDisabledError(feature)
				}
			}
			store := session.NewFileStore(resolveSessionFile(opts))
			sess, _ := store.Load(cmd.Context())
			var gate func() bool
			var mark func()
			var configGate func() bool
			var configMark func()
			if cachePath, err := resolveUpdateCachePath(opts); err == nil {
				checker := updatecheck.New(cachePath)
				gate = checker.ShouldNotifyExpiry
				mark = checker.MarkExpiryNotified
				configGate = checker.ShouldNotifyConfig
				configMark = checker.MarkConfigNotified
			}
			// Courtesy notices stay out of stderr when a program reads it.
			noticeFormat := format
			if jsonErrorsRequested(os.Getenv) {
				noticeFormat = output.FormatJSON
			}
			writeExpiryWarningIfNeeded(cmd.ErrOrStderr(), sess, cmd.Name(), noticeFormat, time.Now(), gate, mark)
			if status, err := loadConfigStatus(opts); err == nil {
				writeConfigLegacyWarningIfNeeded(cmd.ErrOrStderr(), status, cmd.Name(), noticeFormat, configGate, configMark)
			}

			// First-run hint: nudge users with no auth at all toward `tossctl init`.
			// Never blocks; suppressed in non-interactive and JSON/CSV modes.
			if noticeFormat == output.FormatTable {
				hasOfficialCreds := false
				if credFile, _, err := resolveOpenAPIPaths(opts); err == nil {
					if creds, err := official.LoadCredentials(os.Getenv, credFile); err == nil && creds != nil {
						hasOfficialCreds = true
					}
				}
				state := onboarding.State{
					HasSession:       sess != nil,
					HasOfficialCreds: hasOfficialCreds,
				}
				if shouldHintOnboarding(state, tui.IsInteractive(os.Stdin, os.Stdout), cmd.Name()) {
					fmt.Fprintln(cmd.ErrOrStderr(), "First time here? Run `tossctl init` to set up authentication.")
				}
			}

			return nil
		},
		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			if cmd.Parent() != nil && cmd.Parent().Name() == "history" && cmd.Name() != "sync" {
				return
			}
			writeUpdateNoticeIfNeeded(cmd.Context(), cmd.ErrOrStderr(), opts)
		},
	}

	cmd.PersistentFlags().StringVar(
		&opts.outputFormat,
		"output",
		string(output.FormatTable),
		"Output format: table, json, csv",
	)
	cmd.PersistentFlags().StringVar(
		&opts.configDir,
		"config-dir",
		"",
		"Override the config directory",
	)
	cmd.PersistentFlags().StringVar(
		&opts.sessionFile,
		"session-file",
		"",
		"Override the session file path",
	)
	cmd.PersistentFlags().StringVar(
		&opts.backend,
		"backend",
		"",
		"Override routing backend for this run: auto|wts|openapi",
	)
	cmd.PersistentFlags().String("lang", "", "UI language for help, prompts, and table output: en|ko (also TOSSCTL_LANG / LANG)")
	cmd.PersistentFlags().StringSliceVar(&opts.fields, "fields", nil, "Select JSON fields (comma-separated dotted paths; arrays keep their shape; implies JSON)")
	cmd.PersistentFlags().BoolVar(&opts.compact, "compact", false, "Emit JSON without indentation, preserving all selected fields (implies JSON)")

	paperCmd := newPaperCmd(opts)
	cmd.AddCommand(
		newInitCmd(opts),
		newVersionCmd(opts),
		newUpdateCmd(opts),
		newDoctorCmd(opts),
		newConfigCmd(opts),
		newAuthCmd(opts),
		newOpenAPICmd(opts),
		newAccountCmd(opts),
		newPortfolioCmd(opts),
		newHistoryCmd(opts),
		newBankingCmd(opts),
		newLendingCmd(opts),
		newAccumulateCmd(opts),
		newProfitCmd(opts),
		newTaxCmd(opts),
		newOrdersCmd(opts),
		newTransactionsCmd(opts),
		newWatchlistCmd(opts),
		newQuoteCmd(opts),
		newSearchCmd(opts),
		newMarketCmd(opts),
		newSectorCmd(opts),
		newCommunityCmd(opts),
		newOrderCmd(opts),
		newStrategyCmd(opts),
		paperCmd,
		newExportCmd(opts),
		newPushCmd(opts),
		newNotificationsCmd(opts),
		newStreamCmd(opts),
		newMonitorCmd(opts),
		newMCPCmd(opts),
		newOpsCmd(opts),
		newSkillCmd(opts),
		newTelemetryCmd(opts),
	)
	rejectExtraArgs(cmd)

	// Experimental commands remain addressable so an opted-out invocation can
	// explain how to enable them, but do not appear in help discovery until the
	// user's config explicitly opts in.
	defaultHelp := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		enabled, err := experimentEnabled(opts, featuregate.PaperTrading)
		paperCmd.Hidden = err != nil || !enabled
		if commandExperiment(c) == featuregate.PaperTrading && !enabled {
			if err != nil {
				fmt.Fprintln(c.ErrOrStderr(), err)
				return
			}
			fmt.Fprintln(c.ErrOrStderr(), experimentalDisabledError(featuregate.PaperTrading))
			return
		}
		defaultHelp(c, args)
	})

	return cmd
}

// rejectExtraArgs makes every command that does not declare its arguments refuse
// them. cobra's default is to ignore them, so `order place --execute false` or a
// misplaced symbol would run as if it had been understood. Groups are left to
// unknownSubcommand, which can suggest a name.
func rejectExtraArgs(cmd *cobra.Command) {
	for _, child := range cmd.Commands() {
		rejectExtraArgs(child)
	}
	if cmd.Runnable() && !cmd.HasSubCommands() && cmd.Args == nil {
		cmd.Args = cobra.NoArgs
	}
}

func commandExperiment(cmd *cobra.Command) string {
	for current := cmd; current != nil; current = current.Parent() {
		if feature := current.Annotations["experimental"]; feature != "" {
			return feature
		}
	}
	return ""
}

func enabledExperiments(cfg config.File) []string {
	if cfg.Experimental.PaperTrading {
		return []string{featuregate.PaperTrading}
	}
	return nil
}

func experimentEnabled(opts *rootOptions, feature string) (bool, error) {
	cfg, err := loadConfig(opts)
	if err != nil {
		return false, err
	}
	for _, enabled := range enabledExperiments(cfg) {
		if enabled == feature {
			return true, nil
		}
	}
	return false, nil
}

func experimentalDisabledError(feature string) error {
	if feature == featuregate.PaperTrading {
		return fmt.Errorf("experimental feature %q is disabled; run `tossctl config experimental paper-trading --enable` to opt in", feature)
	}
	return fmt.Errorf("experimental feature %q is disabled", feature)
}

// resolveSessionFile mirrors the resolution done in newAppContext but without
// requiring the full app context — PersistentPreRunE runs before subcommands
// have built theirs.
func resolveSessionFile(opts *rootOptions) string {
	if opts.sessionFile != "" {
		return opts.sessionFile
	}
	if opts.configDir != "" {
		return filepath.Join(opts.configDir, "session.json")
	}
	paths, err := config.DefaultPaths()
	if err != nil {
		return ""
	}
	return paths.SessionFile
}

// authSnapshot builds the read-only auth status the operation registry gates
// on: which backends are usable and when they expire. It carries no secrets —
// a bool and a timestamp — so it is safe to hand to an agent, which is why the
// auth_status operation returns it verbatim.
//
// Shared by the two surfaces that build a registry Deps (`tossctl mcp` and
// `tossctl ops`) so they cannot drift into disagreeing about what "connected"
// means.
func authSnapshot(sess *session.Session, off *official.Client, tokenFile string) ops.AuthStatus {
	var status ops.AuthStatus
	if sess != nil {
		// The server-side expiry is authoritative when Toss told us one; the
		// cookie's own expiry is the fallback. A known-expired session is
		// NOT connected — previously any stored session claimed Connected
		// regardless of expiry.
		if sess.ServerExpiresAt != nil {
			status.WTS.ExpiresAt = sess.ServerExpiresAt
		} else {
			status.WTS.ExpiresAt = sess.ExpiresAt
		}
		status.WTS.Connected = status.WTS.ExpiresAt == nil || time.Now().Before(*status.WTS.ExpiresAt)
	}
	if off != nil {
		status.Official.Connected = true
		status.Official.ExpiresAt = readTokenExpiry(tokenFile)
	}
	return status
}

// resolveLineageFile does the same for the lineage cache: the MCP server needs
// the one the CLI uses, or an order placed by an agent cannot be found by a
// later cancel from the terminal.
func resolveLineageFile(opts *rootOptions) string {
	if opts.configDir != "" {
		return filepath.Join(opts.configDir, "trading-lineage.json")
	}
	paths, err := config.DefaultPaths()
	if err != nil {
		return ""
	}
	return paths.LineageFile
}

var expiryWarningSkipCommands = map[string]struct{}{
	"extend":                  {},
	"login":                   {},
	"logout":                  {},
	"status":                  {},
	"import-playwright-state": {},
	"version":                 {},
	"help":                    {},
}

// hintOnboardingSkipCommands lists commands where the first-run onboarding
// hint is noise or would be recursive (init itself, meta commands).
var hintOnboardingSkipCommands = map[string]struct{}{
	"init":       {},
	"help":       {},
	"completion": {},
	"version":    {},
}

// shouldHintOnboarding is a pure helper that returns true when all three
// conditions hold: the user needs onboarding, the terminal is interactive,
// and the command is not in the exclusion set. It never performs I/O.
func shouldHintOnboarding(state onboarding.State, interactive bool, cmdName string) bool {
	if !onboarding.NeedsOnboarding(state) {
		return false
	}
	if !interactive {
		return false
	}
	_, skip := hintOnboardingSkipCommands[cmdName]
	return !skip
}

// writeExpiryWarningIfNeeded prints a session-expiry hint to stderr when the
// session is within 24h of expiry. The optional `gate` and `mark` callbacks
// implement a 1-hour backoff so agents calling tossctl repeatedly don't see
// the same warning on every invocation; pass nil for both to disable the
// backoff (used by unit tests).
func writeExpiryWarningIfNeeded(w io.Writer, sess *session.Session, cmdName string, format output.Format, now time.Time, gate func() bool, mark func()) {
	if sess == nil || sess.ServerExpiresAt == nil {
		return
	}
	if format == output.FormatJSON {
		return
	}
	if _, skip := expiryWarningSkipCommands[cmdName]; skip {
		return
	}
	remaining := sess.ServerExpiresAt.Sub(now)
	if remaining <= 0 || remaining >= 24*time.Hour {
		return
	}
	if gate != nil && !gate() {
		return
	}
	fmt.Fprintf(w, "⚠ session expires in ~%s; run `tossctl auth extend` to renew\n", humanizeDuration(remaining))
	if mark != nil {
		mark()
	}
}

// configWarningSkipCommands lists commands where a config-legacy nudge is
// noise: the config command already prints full status (so the warning would
// be redundant right above it), and version/help don't touch config behavior.
var configWarningSkipCommands = map[string]struct{}{
	"config":  {},
	"doctor":  {},
	"version": {},
	"help":    {},
}

// writeConfigLegacyWarningIfNeeded prints a one-line stderr hint when the
// user's config carries fields that are no longer wired (LegacyFields) or was
// written by an older schema than this binary expects. Previously this drift
// was only surfaced by `tossctl config status`/`doctor`, so a user who never
// re-ran those could keep a stale config silently. The optional gate/mark
// callbacks apply the same 24h backoff as the update notice; pass nil for both
// to disable the backoff (used by unit tests).
func writeConfigLegacyWarningIfNeeded(w io.Writer, status config.Status, cmdName string, format output.Format, gate func() bool, mark func()) {
	if !status.Exists || format == output.FormatJSON {
		return
	}
	if _, skip := configWarningSkipCommands[cmdName]; skip {
		return
	}
	stale := status.SourceSchemaVersion != 0 && status.SourceSchemaVersion < config.SchemaVersion
	if len(status.LegacyFields) == 0 && !stale {
		return
	}
	if gate != nil && !gate() {
		return
	}
	switch {
	case len(status.LegacyFields) > 0:
		fmt.Fprintf(w, "⚠ config has unused legacy field(s): %s — run `tossctl config status` and remove them from %s\n",
			strings.Join(status.LegacyFields, ", "), status.ConfigFile)
	default:
		fmt.Fprintf(w, "⚠ config schema is outdated (v%d, current v%d) — run `tossctl config status` to review %s\n",
			status.SourceSchemaVersion, config.SchemaVersion, status.ConfigFile)
	}
	if mark != nil {
		mark()
	}
}

// loadConfigStatus resolves the config file path and returns its Status without
// requiring the full app context (PersistentPreRunE runs before subcommands
// build theirs).
func loadConfigStatus(opts *rootOptions) (config.Status, error) {
	configFile, err := configFilePath(opts)
	if err != nil {
		return config.Status{}, err
	}
	return config.NewService(configFile).Status(context.Background())
}

// writeUpdateNoticeIfNeeded prints a single stderr line when a newer stable
// tossctl release is available. Output is gated by a 24h backoff in the
// updatecheck cache so cron jobs and AI-agent loops that invoke tossctl many
// times don't see the same notice on every call; JSON/CSV output is still
// skipped so structured pipelines stay clean. Network and config errors are
// silent — the notice is a courtesy, not a correctness signal.
func writeUpdateNoticeIfNeeded(ctx context.Context, stderr io.Writer, opts *rootOptions) {
	if version.Version == "dev" {
		return
	}
	format, err := output.ParseFormat(opts.outputFormat)
	if err != nil || format != output.FormatTable {
		return
	}

	checker := newUpdateChecker(opts)
	if checker == nil {
		return
	}

	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	latest, ok := checker.ShouldNotifyUpdate(checkCtx, version.Version)
	if !ok {
		return
	}

	configFile, _ := configFilePath(opts)
	fmt.Fprintf(
		stderr,
		i18n.T("update.notice"),
		latest,
		version.Version,
		updateActionHint(version.Version),
		configFile,
	)
	checker.MarkUpdateNotified()
}

// updateActionHint returns the right upgrade instruction for the running
// binary's install method, so the "update available" nudge doesn't tell a
// curl-installed user to run `brew upgrade` (or a brew user to run
// `tossctl update`, which would just re-delegate to brew anyway but is a
// confusing detour).
func updateActionHint(currentVersion string) string {
	execPath, err := os.Executable()
	if err != nil {
		return "`tossctl update` " + i18n.T("update.or") + " " + version.ReleasesLatestURL
	}
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	if selfupdate.DetectInstallMethod(execPath, currentVersion) == selfupdate.MethodHomebrew {
		return "`brew upgrade tossctl` " + i18n.T("update.or") + " " + version.ReleasesLatestURL
	}
	return "`tossctl update` " + i18n.T("update.or") + " " + version.ReleasesLatestURL
}

// newUpdateChecker constructs an updatecheck.Checker honoring update_check
// settings in the user's config. Returns nil when the feature is disabled or
// paths cannot be resolved — callers should treat nil as "skip the notice."
//
// The expiry-warning backoff uses the same cache file but is wired through
// resolveUpdateCachePath directly, so disabling update_check does not turn
// off the expiry-warning rate-limit.
func newUpdateChecker(opts *rootOptions) *updatecheck.Checker {
	cfg, err := loadConfig(opts)
	if err != nil || !cfg.UpdateCheck.Enabled {
		return nil
	}
	cachePath, err := resolveUpdateCachePath(opts)
	if err != nil {
		return nil
	}
	return updatecheck.New(cachePath)
}

func resolveUpdateCachePath(opts *rootOptions) (string, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return "", err
	}
	cacheDir := paths.CacheDir
	if opts.configDir != "" {
		cacheDir = filepath.Join(opts.configDir, "cache")
	}
	return filepath.Join(cacheDir, "update-check.json"), nil
}

func loadConfig(opts *rootOptions) (config.File, error) {
	configFile, err := configFilePath(opts)
	if err != nil {
		return config.File{}, err
	}
	return config.NewService(configFile).Load(context.Background())
}

func configFilePath(opts *rootOptions) (string, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return "", err
	}
	if opts.configDir != "" {
		return filepath.Join(opts.configDir, "config.json"), nil
	}
	return paths.ConfigFile, nil
}

// resolveBackend returns the effective routing backend preference.
// The --backend flag takes precedence over cfg.Prefer.
// An empty flag means "use config". Invalid flag values are rejected.
func resolveBackend(cfg config.OpenAPI, flag string) (routing.Preference, error) {
	value := flag
	source := "--backend"
	if value == "" {
		value = string(cfg.Prefer)
		source = "openapi.prefer"
	}
	if prefer, ok := routing.ParsePreference(value); ok {
		return prefer, nil
	}
	return "", invalidInputf("invalid %s value %q: must be one of auto, wts, openapi", source, value)
}

func humanizeDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	hours := int(d.Hours())
	if hours >= 1 {
		minutes := int(d.Minutes()) % 60
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	minutes := int(d.Minutes())
	if minutes >= 1 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

func newAppContext(opts *rootOptions) (*appContext, error) {
	format, err := output.ParseFormat(opts.outputFormat)
	if err != nil {
		return nil, err
	}

	paths, err := config.DefaultPaths()
	if err != nil {
		return nil, err
	}

	if opts.configDir != "" {
		paths.ConfigDir = opts.configDir
		paths.ConfigFile = filepath.Join(opts.configDir, "config.json")
		paths.SessionFile = filepath.Join(opts.configDir, "session.json")
		paths.LineageFile = filepath.Join(opts.configDir, "trading-lineage.json")
		// Everything derived from the cache (auth storage-state, update-check
		// state, doctor orphan scan) must live under the override too, or
		// concurrent per-account --config-dir runs share and trample it.
		paths.CacheDir = filepath.Join(opts.configDir, "cache")
	}

	if opts.sessionFile != "" {
		paths.SessionFile = opts.sessionFile
	}

	store := session.NewFileStore(paths.SessionFile)
	sess, err := store.Load(context.Background())
	if err != nil && !errors.Is(err, session.ErrNoSession) {
		return nil, err
	}

	loginConfig := auth.DefaultLoginConfig(paths.CacheDir)
	configService := config.NewService(paths.ConfigFile)
	cfg, err := configService.Load(context.Background())
	if err != nil {
		return nil, err
	}

	wtsClient := tossclient.New(tossclient.Config{
		Session:       sess,
		TradingPolicy: cfg.Trading,
	})

	prefer, err := resolveBackend(cfg.OpenAPI, opts.backend)
	if err != nil {
		return nil, err
	}

	credFile, tokenFile, err := resolveOpenAPIPaths(opts)
	if err != nil {
		return nil, err
	}
	creds, err := official.LoadCredentials(os.Getenv, credFile)
	if err != nil {
		return nil, fmt.Errorf("loading official credentials: %w", err)
	}

	var off *official.Client
	if creds != nil && cfg.OpenAPI.Enabled && prefer != routing.WTS {
		off = official.New(*creds, tokenFile, official.WithAccountSeq(cfg.OpenAPI.AccountSeq))
	}

	h := hybrid.New(wtsClient, off, hybrid.Policy{Prefer: prefer, Fallback: cfg.OpenAPI.Fallback}, os.Stderr)

	lineage := orderlineage.NewService(paths.LineageFile)
	return &appContext{
		format:        format,
		paths:         paths,
		config:        cfg,
		configService: configService,
		loginConfig:   loginConfig,
		authService: auth.NewService(store, paths.SessionFile, auth.Options{
			LoginConfig:     loginConfig,
			Validator:       wtsClient,
			ExtensionRunner: wtsClient,
		}),
		client:         h,
		session:        sess,
		tokenFile:      tokenFile,
		lineageService: lineage,
		// The trading service records lineage itself, so every surface that
		// mutates through it (cobra, MCP, `ops call`) leaves the same trail.
		tradingService: trading.NewService(cfg.Trading, h.Broker()).
			WithConditionalBroker(h).
			WithStrategyBroker(h).
			WithLineage(lineage),
	}, nil
}
