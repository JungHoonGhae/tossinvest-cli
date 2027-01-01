package official

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
)

// Sentinel errors returned by the official API client.
var (
	ErrTransport    = errors.New("official: transport error")
	ErrAuth         = errors.New("official: authentication failed")
	ErrIPNotAllowed = errors.New("official: IP not allowed")
	ErrRateLimited  = errors.New("official: rate limited")
	ErrServer       = errors.New("official: server error")
	// ErrAccountAmbiguous: several accounts and no openapi.account_seq. It is
	// raised before any request, so reads may fall back to the web session
	// (which uses its own primary account); orders never cross-fallback.
	ErrAccountAmbiguous = errors.New("official: account ambiguous")
	// ErrAccountChanged: the key's only account is not the one this process
	// started with. Raised for order writes only, before anything is sent.
	ErrAccountChanged = errors.New("official: account changed while tossctl was running")
	// ErrOrderBlocked: the user blocked Open API orders in the Toss settings
	// (403 order-blocked). The request was refused; the key itself is fine.
	ErrOrderBlocked = errors.New("official: Open API orders are blocked in the Toss settings")
)

// APIError represents a non-retryable 4xx error from the official API.
// It is a passthrough and does NOT trigger fallback to the unofficial client.
type APIError struct {
	Code int
	Body string // raw; for deciding what happened, never for printing
}

func (e *APIError) Error() string {
	text := fmt.Sprintf("official: API error %d", e.Code)
	if reason := privacy.ServerError(e.Body); reason != "" {
		text += ": " + reason
	}
	return text
}

// rateLimitError is ErrRateLimited plus the server's Retry-After (0 = absent).
type rateLimitError struct{ retryAfter time.Duration }

func (e *rateLimitError) Error() string { return ErrRateLimited.Error() }
func (e *rateLimitError) Unwrap() error { return ErrRateLimited }

// reIPWord matches the standalone word "ip" (case-insensitive after lowercasing).
// Compiled once to avoid repeated allocation on every error path.
var reIPWord = regexp.MustCompile(`\bip\b`)

// classifyStatus maps an HTTP status code (and optional response body) to a
// typed error. 403 with code order-blocked → ErrOrderBlocked, decided before the
// text is searched for "ip". Other 401/403 become ErrIPNotAllowed when the body mentions "ip" as a
// whole word (case-insensitive), otherwise ErrAuth. 429 → ErrRateLimited. ≥500 →
// ErrServer. All other 4xx → *APIError (passthrough, no fallback).
func classifyStatus(code int, body []byte) error {
	switch {
	case code == 403 && errorCode(body) == "order-blocked":
		return ErrOrderBlocked
	case code == 401 || code == 403:
		if reIPWord.Match(bytes.ToLower(body)) {
			return ErrIPNotAllowed
		}
		return ErrAuth
	case code == 429:
		return ErrRateLimited
	case code >= 500:
		return ErrServer
	default:
		return &APIError{Code: code, Body: string(body)}
	}
}

// errorCode returns error.code from an ErrorResponse body, or "".
func errorCode(body []byte) string {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	return envelope.Error.Code
}

// ShouldFallback reports whether err indicates the official API is unavailable
// or the request should be retried via the unofficial (web-session) client.
// Returns true for sentinel errors; false for *APIError passthroughs.
func ShouldFallback(err error) bool {
	// Cancellation is not an availability signal: falling back to WTS on
	// a canceled context wastes work and masks the caller's cancellation.
	// DeadlineExceeded is deliberately NOT here: http.Client.Timeout errors
	// match it (net/http timeoutError.Is), and a hung official server is
	// exactly when the WTS fallback should run.
	if errors.Is(err, context.Canceled) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return false
	}
	return errors.Is(err, ErrTransport) ||
		errors.Is(err, ErrAuth) ||
		errors.Is(err, ErrIPNotAllowed) ||
		errors.Is(err, ErrRateLimited) ||
		errors.Is(err, ErrServer) ||
		errors.Is(err, ErrAccountAmbiguous)
}
