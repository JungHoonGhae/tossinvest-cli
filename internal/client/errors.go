package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

var ErrNoSession = errors.New("no active session")

type StatusError struct {
	StatusCode int
	Endpoint   string
	Body       string
}

func (e *StatusError) Error() string {
	text := fmt.Sprintf("unexpected status %d for %s", e.StatusCode, e.Endpoint)
	if reason := serverErrorSummary(e.Body); reason != "" {
		text += " (" + reason + ")"
	}
	return text
}

const maxServerMessageRunes = 120

var (
	serverErrorCode = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
	// Emails, account-number-like digit runs, and token-like strings.
	sensitiveText = regexp.MustCompile(`\S*@\S*|\d[\d-]{6,}\d|[A-Za-z0-9_+/=-]{24,}`)
	longDigits    = regexp.MustCompile(`\d{7,}`)
)

// serverErrorSummary picks only the error code and a short message out of an
// error body. The body itself may hold account data, so anything outside those
// two fields is dropped and identifier-like text in the message is masked.
func serverErrorSummary(body string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(body), &fields) != nil {
		return ""
	}
	message, _ := fields["message"].(string)
	switch nested := fields["error"].(type) {
	case map[string]any:
		fields = nested
		message, _ = nested["message"].(string)
	case string:
		if message == "" {
			message = nested
		}
	}

	code, _ := fields["code"].(string)
	if !serverErrorCode.MatchString(code) || longDigits.MatchString(code) {
		code = ""
	}
	message = shortServerMessage(message)
	if code != "" && message != "" {
		return code + ": " + message
	}
	return code + message
}

func shortServerMessage(message string) string {
	message = strings.TrimSpace(message)
	if strings.HasPrefix(message, "{") || strings.HasPrefix(message, "[{") || strings.HasPrefix(message, "<") {
		return "" // an embedded payload, not a sentence
	}
	message = sensitiveText.ReplaceAllStringFunc(message, func(match string) string {
		if _, err := time.Parse(time.DateOnly, match); err == nil {
			return match
		}
		return "***"
	})
	message = strings.Join(strings.FieldsFunc(message, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(message); len(runes) > maxServerMessageRunes {
		message = string(runes[:maxServerMessageRunes]) + "…"
	}
	return message
}

// AuthError intentionally does not carry the response body: 401/403 bodies
// from wts-api / wts-cert-api can echo CSRF diagnostics or session-identifying
// fragments, and no caller reads it — only status + endpoint are surfaced to
// users. Dropping the field means debug `%+v` or accidental error-value
// serialization can't leak those fragments.
type AuthError struct {
	StatusCode int
	Endpoint   string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("authenticated request rejected with status %d for %s", e.StatusCode, e.Endpoint)
}

func IsAuthError(err error) bool {
	if err == nil {
		return false
	}

	if errors.Is(err, ErrNoSession) {
		return true
	}

	var authErr *AuthError
	return errors.As(err, &authErr)
}

func newStatusError(statusCode int, endpoint string, body []byte) error {
	if statusCode == 401 || statusCode == 403 {
		return &AuthError{
			StatusCode: statusCode,
			Endpoint:   endpoint,
		}
	}

	return &StatusError{
		StatusCode: statusCode,
		Endpoint:   endpoint,
		Body:       string(body),
	}
}
