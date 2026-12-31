package client

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
)

var ErrNoSession = errors.New("no active session")

type StatusError struct {
	StatusCode int
	Endpoint   string
	Body       string
	RetryAfter time.Duration // Retry-After header; 0 when absent
}

func (e *StatusError) Error() string {
	text := fmt.Sprintf("unexpected status %d for %s", e.StatusCode, e.Endpoint)
	if reason := privacy.ServerError(e.Body); reason != "" {
		text += " (" + reason + ")"
	}
	return text
}

// RateLimited reports whether err is a 429 and how long the server asked
// callers to wait (0 when it did not say).
func RateLimited(err error) (time.Duration, bool) {
	var status *StatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	return status.RetryAfter, true
}

// newResponseError is newStatusError plus the response's Retry-After, given in
// seconds or as an HTTP date.
func newResponseError(resp *http.Response, endpoint string, body []byte) error {
	err := newStatusError(resp.StatusCode, endpoint, body)
	var status *StatusError
	if errors.As(err, &status) {
		header := resp.Header.Get("Retry-After")
		if secs, convErr := strconv.Atoi(header); convErr == nil {
			status.RetryAfter = max(0, time.Duration(secs)*time.Second)
		} else if at, dateErr := http.ParseTime(header); dateErr == nil {
			status.RetryAfter = max(0, time.Until(at))
		}
	}
	return err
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
