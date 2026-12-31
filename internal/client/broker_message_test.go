package client

import (
	"errors"
	"strings"
	"testing"

	tradingflow "github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// Every value is synthetic.
func TestBrokerMessagesAreSafeToPrint(t *testing.T) {
	t.Parallel()
	const dirty = `계좌 999-99-999999 user@example.invalid\u001b[31m 확인`
	unsafe := func(text string) bool {
		return strings.Contains(text, "999") || strings.Contains(text, "example") || strings.Contains(text, "\x1b")
	}
	status := &StatusError{StatusCode: 422, Body: `{"message":"` + dirty + `","holder":"Synthetic Holder"}`}
	for name, err := range map[string]error{
		"prepare": classifyPlacePrepareFailure(status),
		"create":  classifyPlaceCreateFailure(status),
		"unknown": newOutcomeUnknownError(tradingflow.ActionPlace, status),
	} {
		if text := err.Error(); unsafe(text) || !strings.Contains(text, "계좌 *** ***") {
			t.Errorf("%s: %q", name, text)
		}
	}
	for _, body := range []string{`{"holder":"Synthetic Holder","accountNo":"9999999999"}`, "<html>9999999999", ""} {
		if got := extractBrokerMessage(body); got != "" {
			t.Errorf("%s: unknown fields must not be shown, got %q", body, got)
		}
	}
}

// Text hidden from the user still decides the branch.
func TestPrepareBranchReadsTheRawBody(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]tradingflow.Branch{
		`{"message":"` + strings.Repeat("가 ", 200) + `계좌 잔액이 부족해요"}`: tradingflow.BranchFundingRequired,
		`{"result":{"reason":"환전 동의가 필요해요"}}`:                        tradingflow.BranchFXConsentRequired,
		`<html>insufficient balance</html>`:                          tradingflow.BranchFundingRequired,
	} {
		var branch *tradingflow.BranchRequiredError
		if err := classifyPlacePrepareFailure(&StatusError{StatusCode: 422, Body: body}); !errors.As(err, &branch) || branch.Branch != want {
			t.Errorf("%.40s: got %v, want %s", body, err, want)
		}
	}
}
