package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/spf13/cobra"
)

// errorFormatEnv turns on machine-readable errors. It is an environment variable
// rather than a flag because it must also cover errors in the flags themselves,
// and because a tossctl that does not know it ignores it.
const errorFormatEnv = "TOSSCTL_ERROR_FORMAT"

func jsonErrorsRequested(getenv func(string) string) bool {
	return strings.EqualFold(strings.TrimSpace(getenv(errorFormatEnv)), "json")
}

// errorReport is a published contract: see the agent guide on the website and
// skills/tossctl/SKILL.md before changing a field or a code.
type errorReport struct {
	Code       telemetry.Error `json:"code"`
	Message    string          `json:"message"`
	HTTPStatus int             `json:"http_status,omitempty"`
	Retryable  bool            `json:"retryable"`
	Next       string          `json:"next"`
}

func writeJSONError(w io.Writer, report errorReport) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false) // hints contain <placeholders>
	_ = enc.Encode(struct {
		Error errorReport `json:"error"`
	}{report})
}

// effect is what a failed command may have changed at the broker.
type effect int

const (
	effectNone effect = iota
	effectState
	effectOrder
)

func commandEffect(cmd *cobra.Command) effect {
	if cmd.Annotations["writes_state"] == "possible" { // ops call: the operation decides
		if args := cmd.Flags().Args(); len(args) > 0 {
			if op, ok := ops.NewCatalog(featuregate.PaperTrading).Get(args[0]); ok {
				return operationEffect(op)
			}
		}
	}
	switch {
	case cmd.Annotations["mutating"] != "":
		return effectOrder
	case cmd.Annotations["writes_state"] != "":
		return effectState
	}
	return effectNone
}

func operationEffect(op ops.Operation) effect {
	switch {
	case op.Mutation != nil && op.Mutation.RiskLevel == ops.MutationRiskFinancial:
		return effectOrder
	case op.Mutation != nil || op.Write:
		return effectState
	}
	return effectNone
}

const (
	checkOrdersFirst = "The request may have reached the broker. Do not resend it. First check `tossctl orders list` and `tossctl orders completed` (with only an Open API key: `tossctl orders official`; for conditional orders: `tossctl order conditional list`), then ask the user."
	// checkOrdersFirstMCP is the same advice in terms of catalog operations.
	checkOrdersFirstMCP   = "The request may have reached the broker. Do not resend it. First check pending_orders and completed_orders (with only an Open API key: orders; for conditional orders: conditional_orders), then ask the user."
	checkStrategyFirst    = "The strategy may already be deleted. Do not resend the request. First check `tossctl strategy show <strategy-id>`, then ask the user."
	checkStrategyFirstMCP = "The strategy may already be deleted. Do not resend the request. First check strategy and strategy_runs, then ask the user."
	checkStateFirst       = "The change may already have been applied. Read the current state back before trying again."
)

const deleteStrategyOperation = "delete_strategy"

// deletesStrategy reports whether cmd's order effect is a strategy delete, whose
// outcome shows in the strategy rather than in the order list.
func deletesStrategy(cmd *cobra.Command) bool {
	if cmd.CommandPath() == "tossctl strategy delete" {
		return true
	}
	args := cmd.Flags().Args()
	return cmd.Annotations["writes_state"] == "possible" && len(args) > 0 && args[0] == deleteStrategyOperation
}

// notSent reports a strategy delete, or its preview, that failed while reading
// the strategy or the account, so the strategy is as it was.
func notSent(err error) bool { return errors.Is(failureCause(err), trading.ErrNotSent) }

func (report errorReport) withoutEffect() errorReport {
	report.Next = "No delete was sent; the strategy is unchanged by this command. " + report.Next
	return report
}

// describeFailure adds what a caller may safely do next to the shared failure
// category. When it is unclear whether a write went through, it never suggests
// a retry.
func describeFailure(cmd *cobra.Command, err error, started bool) errorReport {
	code, status := classifyCommandFailure(cmd, err, started)
	report := errorReport{Code: code, Message: errorMessage(err), HTTPStatus: status, Next: nextStep(cmd, err, code)}
	check := checkOrdersFirst
	if deletesStrategy(cmd) {
		if notSent(err) {
			return report.withoutEffect()
		}
		check = checkStrategyFirst
	}
	return report.settle(commandEffect(cmd), readsAPI(cmd), check)
}

// describeOperationFailure is describeFailure for an MCP call. op is nil when
// the call never reached an operation. A write without execute=true is a preview
// and changes nothing, but it is not marked retryable either.
func describeOperationFailure(op *ops.Operation, args map[string]any, err error) errorReport {
	code, status := classifyFailure(err)
	report := errorReport{Code: code, Message: errorMessage(err), HTTPStatus: status}
	if code == telemetry.ErrUsage {
		report.Next = "Correct the operation id or its params. See describe_operation."
	} else {
		report.Next = nextStep(nil, err, code)
	}
	what, reads := effectNone, false
	if op != nil {
		reads = !op.Write && op.Mutation == nil && op.Backend != "none"
		if execute, _ := args["execute"].(bool); execute {
			what = operationEffect(*op)
		}
	}
	check := checkOrdersFirstMCP
	if op != nil && op.ID == deleteStrategyOperation {
		if notSent(err) {
			return report.withoutEffect()
		}
		check = checkStrategyFirstMCP
	}
	if code == telemetry.ErrOrderUnconfirmed {
		report.Next = check
	}
	return report.settle(what, reads, check)
}

func reportOperationFailure(op *ops.Operation, args map[string]any, err error) any {
	return describeOperationFailure(op, args, err)
}

// settle decides whether a repeat is safe, given what the failed call may have
// changed.
func (report errorReport) settle(what effect, readsAPI bool, checkOrders string) errorReport {
	switch report.Code {
	case telemetry.ErrUsage, telemetry.ErrTradingGate, telemetry.ErrNoSession, telemetry.ErrOfficialRequired,
		telemetry.ErrAccountAmbiguous, telemetry.ErrBrokerRejected:
		return report // raised before anything was submitted, or refused outright
	}
	switch what {
	case effectOrder:
		switch report.Code {
		case telemetry.ErrTimeout, telemetry.ErrNetwork, telemetry.ErrCanceled, telemetry.ErrDecode,
			telemetry.ErrServerStatus, telemetry.ErrUnexpectedStatus:
			// None of these prove that the broker refused the order.
			report.Code = telemetry.ErrOrderUnconfirmed
		}
		if report.Code == telemetry.ErrOrderUnconfirmed {
			report.Next = checkOrders
		} else {
			report.Next = checkOrders + " " + report.Next
		}
	case effectState:
		report.Next = checkStateFirst + " " + report.Next
	default:
		if readsAPI && passing(report.Code) {
			report.Retryable = true
			report.Next = "Wait a moment, then retry a few times at most."
			if report.Code == telemetry.ErrRateLimited {
				report.Next = "Wait at least several seconds, back off between attempts, and send fewer requests."
			}
		}
	}
	return report
}

// readsAPI reports whether a command only reads an API, so repeating it is
// harmless. Login commands are left out because each attempt asks the user for
// an approval.
func readsAPI(cmd *cobra.Command) bool {
	switch cmd.Annotations["source"] {
	case "official", "wts", "both":
	default:
		return false
	}
	_, group, _ := reportedName(cmd)
	return group != "auth" && group != "openapi"
}

// passing reports whether a failure may go away by itself.
func passing(code telemetry.Error) bool {
	switch code {
	case telemetry.ErrTimeout, telemetry.ErrNetwork, telemetry.ErrRateLimited, telemetry.ErrServerStatus:
		return true
	}
	return false
}

func nextStep(cmd *cobra.Command, err error, code telemetry.Error) string {
	switch code {
	case telemetry.ErrUsage:
		return "Correct the command, flags, or values. See `" + cmd.CommandPath() + " --help`."
	case telemetry.ErrCanceled, telemetry.ErrTimeout, telemetry.ErrNetwork, telemetry.ErrServerStatus, telemetry.ErrRateLimited:
		return "Ask the user before running it again."
	case telemetry.ErrNoSession:
		return "Ask the user to run `tossctl auth login`. An agent cannot approve the login."
	case telemetry.ErrAuthRejected:
		if backend, _ := failedBackend(err); backend == telemetry.BackendOpenAPI {
			return "Check `tossctl openapi status` and ask the user to renew the Open API key."
		}
		return "Ask the user to run `tossctl auth extend` or `tossctl auth login`."
	case telemetry.ErrOfficialRequired:
		return "Ask the user to connect an Open API key with `tossctl openapi login`."
	case telemetry.ErrIPNotAllowed:
		return "Preview `tossctl openapi ip replace-current` and apply it only if the user approves."
	case telemetry.ErrAccountAmbiguous:
		if errors.Is(failureCause(err), official.ErrAccountChanged) {
			return "Nothing was sent. Ask the user to check which account to use, restart the running tossctl process, and start again from a new preview."
		}
		return "Ask the user which account to use and set `openapi.account_seq` in config.json."
	case telemetry.ErrTradingGate:
		return "Nothing was sent. Run the matching preview and let the user decide; do not change trading settings or guess the confirm token."
	case telemetry.ErrBrokerAction:
		return "Ask the user to finish the step in the Toss app or web, then start again from a new preview."
	case telemetry.ErrBrokerRejected:
		if errors.Is(failureCause(err), official.ErrOrderBlocked) {
			return "Nothing was placed or changed. Ask the user to lift the order block in the Open API settings of the Toss app or web; they may have set it on purpose, so do not try another route."
		}
		return "The broker refused the order. Show the user the reason and start again from a new preview."
	case telemetry.ErrOrderUnconfirmed:
		return checkOrdersFirst
	case telemetry.ErrDecode, telemetry.ErrUnexpectedStatus:
		return "Toss may have changed its API. Check `tossctl monitor api` and `tossctl update --check`."
	}
	return "Read the message. Do not repeat the same command unchanged."
}

// errorMessage is the text a person would have seen, with identifiers masked.
func errorMessage(err error) string {
	message := err.Error()
	if home, homeErr := os.UserHomeDir(); homeErr == nil && len(home) > 1 {
		message = strings.ReplaceAll(message, home, "~")
	}
	return strings.TrimSpace(privacy.ErrorText(message))
}
