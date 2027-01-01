package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/auth"
	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/tui"
	"github.com/JungHoonGhae/tossinvest-cli/internal/version"
	"github.com/spf13/cobra"
)

const telemetryDocsURL = "https://github.com/" + version.Repo + "/blob/main/docs/telemetry.md"

// execute runs the command tree and, once the command's own work and output are
// finished, reports the outcome if the user opted in. cobra prints the error
// itself unless the caller asked for the machine-readable form.
func execute(root *cobra.Command) error {
	started := false
	preRun := root.PersistentPreRunE
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		started = true
		return preRun(cmd, args)
	}
	jsonErrors := jsonErrorsRequested(os.Getenv)
	if jsonErrors {
		root.SilenceErrors = true
	}
	begin := time.Now()
	cmd, err := unknownSubcommand(root, os.Args[1:])
	if err == nil {
		cmd, err = root.ExecuteC()
	} else if !jsonErrors {
		cmd.PrintErrln(cmd.ErrPrefix(), err.Error())
		cmd.PrintErrf("Run '%v --help' for usage.\n", cmd.CommandPath())
	}
	reportCommand(cmd, err, started, time.Since(begin))
	if err != nil && jsonErrors {
		writeJSONError(os.Stderr, describeFailure(cmd, err, started))
	}
	return err
}

// unknownSubcommand catches a mistyped subcommand such as `tossctl quote gte`.
// cobra rejects unknown names only at the root; below it, a group prints its
// help and succeeds, which a script takes for a result. A group on its own and
// --help are left to cobra.
func unknownSubcommand(root *cobra.Command, args []string) (*cobra.Command, error) {
	root.InitDefaultCompletionCmd(args...) // a group too, added by cobra on execution
	cmd, rest, err := root.Find(args)
	if err != nil || !cmd.HasParent() || !cmd.HasSubCommands() || cmd.Runnable() && cmd.Args != nil {
		return nil, nil
	}
	cmd.InitDefaultHelpFlag()
	// On a flag error the words before it are still collected. Flags of the
	// intended subcommand are unknown here, so the wrong name is what to report.
	_ = cmd.ParseFlags(rest)
	words := cmd.Flags().Args()
	if help, _ := cmd.Flags().GetBool("help"); help || len(words) == 0 {
		return nil, nil
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2 // cobra's own default for the root
	}
	message := fmt.Sprintf("unknown command %q for %q", words[0], cmd.CommandPath())
	if similar := cmd.SuggestionsFor(words[0]); len(similar) > 0 {
		message += "\n\nDid you mean this?\n\t" + strings.Join(similar, "\n\t") + "\n"
	}
	return cmd, errors.New(message)
}

// reportedName is the only source of command names in CLI events. The names it
// can return are listed in website-fumadocs/lib/telemetry-contract.json.
func reportedName(cmd *cobra.Command) (name, group string, ok bool) {
	name = strings.TrimPrefix(strings.TrimPrefix(cmd.CommandPath(), "tossctl"), " ")
	group, _, _ = strings.Cut(name, " ")
	if group == "telemetry" || group == "completion" || strings.HasPrefix(group, "__") {
		return "", "", false
	}
	if name == "" {
		name = "unknown" // nothing matched; what was typed stays local
	}
	return name, group, true
}

func reportCommand(cmd *cobra.Command, err error, started bool, elapsed time.Duration) {
	if !started && err == nil {
		return // help output
	}
	name, group, ok := reportedName(cmd)
	if !ok {
		return
	}
	configDir, ok := telemetryConfigDir(cmd.Root())
	if !ok {
		return
	}

	failure, status := telemetry.Error(""), 0
	if err != nil {
		failure, status = classifyCommandFailure(cmd, err, started)
	}
	event := telemetry.New(version.Version, telemetry.CLI, name, commandBackend(cmd, configDir, err), failure, status, elapsed)

	if telemetry.PreviewRequested(os.Getenv) {
		if body, encodeErr := event.Encode(); encodeErr == nil {
			fmt.Fprintf(os.Stderr, "telemetry preview (not sent): %s\n", body)
		}
		return
	}
	state := telemetry.Resolve(configDir, os.Getenv)
	if state.Enabled {
		telemetry.SendDetached(event)
		return
	}
	if err == nil && state.Reason == telemetry.ReasonNotAsked && mayAskTelemetry(cmd, group) {
		askTelemetry(os.Stderr, configDir, event)
	}
}

// telemetryConfigDir finds the directory whose stored choice applies. When flag
// parsing stopped before --config-dir was read, the right directory is unknown,
// and using the default one could apply someone else's yes.
func telemetryConfigDir(root *cobra.Command) (string, bool) {
	flag := root.PersistentFlags().Lookup("config-dir")
	if flag.Changed {
		return flag.Value.String(), true
	}
	for _, arg := range os.Args[1:] {
		if arg == "--config-dir" || strings.HasPrefix(arg, "--config-dir=") {
			return "", false
		}
	}
	paths, err := config.DefaultPaths()
	return paths.ConfigDir, err == nil
}

// mayAskTelemetry keeps the one-time question away from scripts, orders, and
// other state changes.
func mayAskTelemetry(cmd *cobra.Command, group string) bool {
	switch group {
	case "order", "paper", "mcp", "ops", "push", "stream", "monitor", "update":
		return false
	}
	if cmd.Annotations["mutating"] != "" || cmd.Annotations["writes_state"] != "" {
		return false
	}
	format, err := cmd.Root().PersistentFlags().GetString("output")
	return err == nil && output.Format(format) == output.FormatTable &&
		tui.IsTerminal(os.Stdin, os.Stdout, os.Stderr)
}

// askTelemetry shows the event the finished command would have produced and
// asks once. Anything but an explicit yes, including Ctrl-C, is stored as no.
func askTelemetry(w io.Writer, configDir string, example telemetry.Event) {
	fmt.Fprintf(w, "\n%s\n", telemetryDisclosure(example))
	accepted, err := tui.Confirm(i18n.T("telemetry.prompt.title"))
	accepted = accepted && err == nil
	if telemetry.SaveChoice(configDir, accepted) != nil {
		return
	}
	if accepted {
		fmt.Fprintln(w, i18n.T("telemetry.msg.on"))
	} else {
		fmt.Fprintln(w, i18n.T("telemetry.msg.off"))
	}
}

func telemetryDisclosure(example telemetry.Event) string {
	body, _ := json.MarshalIndent(example, "  ", "  ")
	return i18n.Tf("telemetry.disclosure", string(body), telemetryDocsURL)
}

func newTelemetryCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "telemetry", Short: i18n.T("telemetry.short"), Long: i18n.T("telemetry.long")}
	example := func() telemetry.Event {
		return telemetry.New(version.Version, telemetry.CLI, "quote get", telemetry.BackendWTS, telemetry.ErrServerStatus, 503, 1500*time.Millisecond)
	}
	set := func(cmd *cobra.Command, enabled bool) error {
		configDir, ok := telemetryConfigDir(cmd.Root())
		if !ok {
			return fmt.Errorf("cannot determine the config directory")
		}
		if err := telemetry.SaveChoice(configDir, enabled); err != nil {
			return err
		}
		return writeTelemetryState(cmd.OutOrStdout(), opts, configDir)
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "status", Short: i18n.T("telemetry.status.short"), Args: cobra.NoArgs,
			Annotations: map[string]string{"source": "local"},
			RunE: func(cmd *cobra.Command, _ []string) error {
				configDir, ok := telemetryConfigDir(cmd.Root())
				if !ok {
					return fmt.Errorf("cannot determine the config directory")
				}
				return writeTelemetryState(cmd.OutOrStdout(), opts, configDir)
			},
		},
		&cobra.Command{
			Use: "on", Short: i18n.T("telemetry.on.short"), Args: cobra.NoArgs,
			Annotations: mutationAnnotations("local", "system", "preference", "reversible"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				if !telemetry.Configured() {
					return fmt.Errorf("this build has no telemetry collector, so there is nothing to turn on")
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "%s\n\n", telemetryDisclosure(example()))
				return set(cmd, true)
			},
		},
		&cobra.Command{
			Use: "off", Short: i18n.T("telemetry.off.short"), Args: cobra.NoArgs,
			Annotations: mutationAnnotations("local", "system", "preference", "reversible"),
			RunE:        func(cmd *cobra.Command, _ []string) error { return set(cmd, false) },
		},
		&cobra.Command{
			Use: "preview", Short: i18n.T("telemetry.preview.short"), Args: cobra.NoArgs,
			Annotations: map[string]string{"source": "local"},
			RunE: func(cmd *cobra.Command, _ []string) error {
				body, err := example().Encode()
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.ErrOrStderr(), i18n.T("telemetry.preview.hint"))
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", body)
				return err
			},
		},
	)
	return cmd
}

func writeTelemetryState(w io.Writer, opts *rootOptions, configDir string) error {
	state := telemetry.Resolve(configDir, os.Getenv)
	switch output.Format(opts.outputFormat) {
	case output.FormatJSON:
		return output.WriteJSON(w, struct {
			telemetry.State
			Collector  string `json:"collector"`
			ChoiceFile string `json:"choice_file"`
		}{state, telemetry.Endpoint, telemetry.ConsentPath(configDir)})
	case output.FormatCSV:
		return fmt.Errorf("csv output is not supported for telemetry")
	}
	value := "off"
	if state.Enabled {
		value = "on"
	}
	_, err := fmt.Fprintf(w, "telemetry: %s — %s\n", value, i18n.T("telemetry.reason."+string(state.Reason)))
	return err
}

// commandBackend reports which API the command talks to: the one that failed
// when known, otherwise the declared source narrowed by the routing preference.
func commandBackend(cmd *cobra.Command, configDir string, err error) telemetry.Backend {
	switch cmd.Annotations["source"] {
	case "official":
		return telemetry.BackendOpenAPI
	case "wts":
		return telemetry.BackendWTS
	case "both":
	default:
		return telemetry.BackendLocal
	}
	if backend, ok := failedBackend(err); ok {
		return backend
	}
	opts := &rootOptions{configDir: configDir}
	flag, _ := cmd.Root().PersistentFlags().GetString("backend")
	cfg, loadErr := loadConfig(opts)
	prefer, preferErr := resolveBackend(cfg.OpenAPI, flag)
	if loadErr == nil && preferErr == nil {
		switch prefer {
		case routing.WTS:
			return telemetry.BackendWTS
		case routing.OpenAPI:
			return telemetry.BackendOpenAPI
		}
	}
	return telemetry.BackendAuto
}

func failedBackend(err error) (telemetry.Backend, bool) {
	cause := failureCause(err)
	var authErr *tossclient.AuthError
	var statusErr *tossclient.StatusError
	if errors.As(cause, &authErr) || errors.As(cause, &statusErr) {
		return telemetry.BackendWTS, true
	}
	var apiErr *official.APIError
	if errors.As(cause, &apiErr) || official.ShouldFallback(cause) || errors.Is(cause, official.ErrOrderBlocked) {
		return telemetry.BackendOpenAPI, true
	}
	return "", false
}

// classifyCommandFailure is classifyFailure for a CLI command: whatever stopped
// it before it started is a usage error.
func classifyCommandFailure(cmd *cobra.Command, err error, started bool) (telemetry.Error, int) {
	if !started || cmd.ValidateRequiredFlags() != nil {
		return telemetry.ErrUsage, 0
	}
	return classifyFailure(err)
}

// classifyFailure maps an error to a predefined category by type only. Error
// text is never read, let alone sent.
func classifyFailure(err error) (telemetry.Error, int) {
	err = failureCause(err)
	var (
		unknown  *trading.OutcomeUnknownError
		branch   *trading.BranchRequiredError
		rejected *trading.PrepareRejectedError
		disabled *trading.DisabledActionError
		authErr  *tossclient.AuthError
		status   *tossclient.StatusError
		apiErr   *official.APIError
		netErr   net.Error
		syntax   *json.SyntaxError
		mismatch *json.UnmarshalTypeError
	)
	is := func(targets ...error) bool {
		for _, target := range targets {
			if errors.Is(err, target) {
				return true
			}
		}
		return false
	}
	switch {
	case errors.As(err, &unknown): // first: it wraps the timeout or cancellation
		return telemetry.ErrOrderUnconfirmed, 0
	case errors.As(err, &branch):
		return telemetry.ErrBrokerAction, branch.StatusCode
	case errors.As(err, &rejected):
		return telemetry.ErrBrokerRejected, rejected.StatusCode
	case is(trading.ErrInteractiveAuthRequired):
		return telemetry.ErrBrokerAction, 0
	case is(trading.ErrPlaceNotReconciled, trading.ErrCancelStillPending):
		return telemetry.ErrOrderUnconfirmed, 0
	case errors.As(err, &disabled), is(trading.ErrExecuteRequired, trading.ErrLiveActionsDisabled,
		trading.ErrConfirmMismatch, trading.ErrLiveMutationPending, trading.ErrPlaceUnsupported, trading.ErrStrategyEnded):
		return telemetry.ErrTradingGate, 0
	case is(context.Canceled):
		return telemetry.ErrCanceled, 0
	case errors.As(err, &authErr):
		return telemetry.ErrAuthRejected, authErr.StatusCode
	case errors.As(err, &status):
		return classifyStatus(status.StatusCode)
	case errors.As(err, &apiErr):
		return classifyStatus(apiErr.Code)
	case is(official.ErrOrderBlocked):
		return telemetry.ErrBrokerRejected, 403
	case is(official.ErrIPNotAllowed):
		return telemetry.ErrIPNotAllowed, 0
	case is(official.ErrAuth):
		return telemetry.ErrAuthRejected, 0
	case is(official.ErrRateLimited):
		return telemetry.ErrRateLimited, 429
	case is(official.ErrServer):
		return telemetry.ErrServerStatus, 0
	case is(official.ErrAccountAmbiguous, official.ErrAccountChanged):
		return telemetry.ErrAccountAmbiguous, 0
	case is(ops.ErrInvalidInput):
		return telemetry.ErrUsage, 0
	case is(hybrid.ErrOfficialAccessRequired):
		return telemetry.ErrOfficialRequired, 0
	case is(session.ErrNoSession, tossclient.ErrNoSession):
		return telemetry.ErrNoSession, 0
	case is(context.DeadlineExceeded, auth.ErrExtensionTimeout), errors.As(err, &netErr) && netErr.Timeout():
		return telemetry.ErrTimeout, 0
	case is(official.ErrTransport), errors.As(err, &netErr):
		return telemetry.ErrNetwork, 0
	case errors.As(err, &syntax), errors.As(err, &mismatch):
		return telemetry.ErrDecode, 0
	}
	return telemetry.ErrOther, 0
}

func classifyStatus(code int) (telemetry.Error, int) {
	switch {
	case code == 429:
		return telemetry.ErrRateLimited, code
	case code >= 400 && code < 500:
		return telemetry.ErrClientStatus, code
	case code >= 500 && code < 600:
		return telemetry.ErrServerStatus, code
	}
	return telemetry.ErrUnexpectedStatus, code
}

// explainedError is a user-facing message that remembers which error it
// replaced. The original is reachable only through failureCause, not Unwrap, so
// errors.Is and errors.As behave exactly as they did on the bare message.
type explainedError struct {
	error
	cause error
}

func (e *explainedError) Unwrap() error { return errors.Unwrap(e.error) }

func explain(message, cause error) error {
	if message == nil || errors.Is(message, cause) {
		return message
	}
	return &explainedError{error: message, cause: cause}
}

func failureCause(err error) error {
	var explained *explainedError
	for errors.As(err, &explained) {
		err = explained.cause
	}
	return err
}

// mcpTelemetry returns the observer for MCP operation calls. The stored choice
// is read on every call so `tossctl telemetry off` reaches a running server.
func mcpTelemetry(configDir string) func(ops.Operation, error, time.Duration) {
	slots := make(chan struct{}, 4)
	return func(op ops.Operation, err error, elapsed time.Duration) {
		if telemetry.PreviewRequested(os.Getenv) || !telemetry.Resolve(configDir, os.Getenv).Enabled {
			return
		}
		backend := telemetry.BackendOpenAPI
		switch op.Backend {
		case "wts":
			backend = telemetry.BackendWTS
		case "none":
			backend = telemetry.BackendLocal
		case "auto":
			backend = telemetry.BackendAuto
			if failed, ok := failedBackend(err); ok {
				backend = failed
			}
		}
		failure, status := telemetry.Error(""), 0
		if err != nil {
			failure, status = classifyFailure(err)
		}
		event := telemetry.New(version.Version, telemetry.MCP, op.ID, backend, failure, status, elapsed)
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				telemetry.Send(context.Background(), event)
			}()
		default: // the collector is slow; drop rather than queue
		}
	}
}
