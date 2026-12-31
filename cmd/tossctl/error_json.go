package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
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
				switch {
				case op.Mutation != nil && op.Mutation.RiskLevel == ops.MutationRiskFinancial:
					return effectOrder
				case op.Mutation != nil || op.Write:
					return effectState
				}
				return effectNone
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

const (
	checkOrdersFirst = "The request may have reached the broker. Do not resend it. First check `tossctl orders list` and `tossctl orders completed` (with only an Open API key: `tossctl orders official`; for conditional orders: `tossctl order conditional list`), then ask the user."
	checkStateFirst  = "The change may already have been applied. Read the current state back before trying again."
)

// describeFailure adds what a caller may safely do next to the shared failure
// category. When it is unclear whether a write went through, it never suggests
// a retry.
func describeFailure(cmd *cobra.Command, err error, started bool) errorReport {
	code, status := classifyCommandFailure(cmd, err, started)
	report := errorReport{Code: code, Message: errorMessage(err), HTTPStatus: status, Next: nextStep(cmd, err, code)}

	switch code {
	case telemetry.ErrUsage, telemetry.ErrTradingGate, telemetry.ErrNoSession, telemetry.ErrOfficialRequired,
		telemetry.ErrAccountAmbiguous, telemetry.ErrBrokerRejected:
		return report // raised before anything was submitted, or refused outright
	}
	switch commandEffect(cmd) {
	case effectOrder:
		switch code {
		case telemetry.ErrTimeout, telemetry.ErrNetwork, telemetry.ErrCanceled, telemetry.ErrDecode,
			telemetry.ErrServerStatus, telemetry.ErrUnexpectedStatus:
			// None of these prove that the broker refused the order.
			report.Code = telemetry.ErrOrderUnconfirmed
		}
		if report.Code == telemetry.ErrOrderUnconfirmed {
			report.Next = checkOrdersFirst
		} else {
			report.Next = checkOrdersFirst + " " + report.Next
		}
	case effectState:
		report.Next = checkStateFirst + " " + report.Next
	default:
		if isRetryable(cmd, code) {
			report.Retryable = true
			report.Next = "Wait a moment, then retry a few times at most."
			if code == telemetry.ErrRateLimited {
				report.Next = "Wait at least several seconds, back off between attempts, and send fewer requests."
			}
		}
	}
	return report
}

// isRetryable allows a repeat only for API reads that failed in passing. Login
// commands are left out because each attempt asks the user for an approval.
func isRetryable(cmd *cobra.Command, code telemetry.Error) bool {
	switch cmd.Annotations["source"] {
	case "official", "wts", "both":
	default:
		return false
	}
	if _, group, _ := reportedName(cmd); group == "auth" || group == "openapi" {
		return false
	}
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
		return "Ask the user which account to use and set `openapi.account_seq` in config.json."
	case telemetry.ErrTradingGate:
		return "Nothing was sent. Run the matching preview and let the user decide; do not change trading settings or guess the confirm token."
	case telemetry.ErrBrokerAction:
		return "Ask the user to finish the step in the Toss app or web, then start again from a new preview."
	case telemetry.ErrBrokerRejected:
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
	// The official client keeps the whole response body in its error.
	var apiErr *official.APIError
	if errors.As(failureCause(err), &apiErr) && apiErr.Body != "" {
		message = strings.ReplaceAll(message, apiErr.Body, tossclient.ServerErrorSummary(apiErr.Body))
	}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && len(home) > 1 {
		message = strings.ReplaceAll(message, home, "~")
	}
	return strings.TrimSpace(privacy.ErrorText(message))
}
