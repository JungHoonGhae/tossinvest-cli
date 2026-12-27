// Package telemetry builds, gates, and sends the anonymous usage events that a
// user opted in to. It knows nothing about commands, accounts, or error text:
// callers hand it values from the closed sets below, and Validate rejects
// anything else. See docs/telemetry.md for the promises this code keeps.
package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"runtime"
	"slices"
	"time"
)

// SchemaVersion identifies the event layout. Adding a field or widening what a
// field may carry also requires bumping ConsentVersion.
const SchemaVersion = 1

// Event is everything that can ever leave the machine. There is deliberately
// no user, machine, session, or time field.
type Event struct {
	Schema     int     `json:"schema"`
	Version    string  `json:"version"`
	OS         string  `json:"os"`
	Arch       string  `json:"arch"`
	Surface    Surface `json:"surface"`
	Command    string  `json:"command"`
	Backend    Backend `json:"backend"`
	OK         bool    `json:"ok"`
	Error      Error   `json:"error,omitempty"`
	HTTPStatus int     `json:"http_status,omitempty"`
	Duration   string  `json:"duration"`
}

type Surface string

const (
	CLI Surface = "cli"
	MCP Surface = "mcp"
)

type Backend string

const (
	BackendWTS     Backend = "wts"
	BackendOpenAPI Backend = "openapi"
	// BackendAuto means either backend may have answered.
	BackendAuto  Backend = "auto"
	BackendLocal Backend = "local"
)

// Error is a predefined failure category, never error text.
type Error string

const (
	ErrUsage             Error = "usage"
	ErrCanceled          Error = "canceled"
	ErrTimeout           Error = "timeout"
	ErrNetwork           Error = "network"
	ErrNoSession         Error = "no_session"
	ErrAuthRejected      Error = "auth_rejected"
	ErrOfficialRequired  Error = "official_required"
	ErrIPNotAllowed      Error = "ip_not_allowed"
	ErrAccountAmbiguous  Error = "account_ambiguous"
	ErrRateLimited       Error = "rate_limited"
	ErrClientStatus      Error = "http_4xx"
	ErrServerStatus      Error = "http_5xx"
	ErrUnexpectedStatus  Error = "http_other"
	ErrDecode            Error = "decode"
	ErrTradingGate       Error = "trading_gate"
	ErrBrokerAction      Error = "broker_action_required"
	ErrBrokerRejected    Error = "broker_rejected"
	ErrOrderUnconfirmed  Error = "order_unconfirmed"
	ErrOther             Error = "other"
	maxCommandNameLength       = 64
	maxEventBytes              = 1024
)

var (
	errorValues = []Error{
		ErrUsage, ErrCanceled, ErrTimeout, ErrNetwork, ErrNoSession, ErrAuthRejected,
		ErrOfficialRequired, ErrIPNotAllowed, ErrAccountAmbiguous, ErrRateLimited,
		ErrClientStatus, ErrServerStatus, ErrUnexpectedStatus, ErrDecode, ErrTradingGate,
		ErrBrokerAction, ErrBrokerRejected, ErrOrderUnconfirmed, ErrOther,
	}
	backendValues  = []Backend{BackendWTS, BackendOpenAPI, BackendAuto, BackendLocal}
	durationValues = []string{"lt_100ms", "lt_1s", "lt_3s", "lt_10s", "lt_60s", "ge_60s"}
	osValues       = []string{"darwin", "linux", "windows", "other"}
	archValues     = []string{"amd64", "arm64", "other"}

	releaseVersion = regexp.MustCompile(`^\d{1,4}\.\d{1,4}\.\d{1,4}$`)
	commandName    = regexp.MustCompile(`^[a-z][a-z0-9]*([ _-][a-z0-9]+)*$`)
)

// New fills the fields that depend only on the build and coarsens the rest.
// command must come from the command tree or the operation catalog, never from
// what the user typed.
func New(version string, surface Surface, command string, backend Backend, failure Error, httpStatus int, elapsed time.Duration) Event {
	if !releaseVersion.MatchString(version) {
		version = "other" // a custom build string could identify its builder
	}
	if httpStatus < 100 || httpStatus > 599 {
		httpStatus = 0
	}
	return Event{
		Schema:     SchemaVersion,
		Version:    version,
		OS:         oneOf(runtime.GOOS, osValues),
		Arch:       oneOf(runtime.GOARCH, archValues),
		Surface:    surface,
		Command:    command,
		Backend:    backend,
		OK:         failure == "",
		Error:      failure,
		HTTPStatus: httpStatus,
		Duration:   durationBucket(elapsed),
	}
}

func oneOf(value string, allowed []string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return "other"
}

func durationBucket(d time.Duration) string {
	for i, limit := range []time.Duration{100 * time.Millisecond, time.Second, 3 * time.Second, 10 * time.Second, time.Minute} {
		if d < limit {
			return durationValues[i]
		}
	}
	return durationValues[len(durationValues)-1]
}

var errInvalidEvent = errors.New("telemetry: event outside the allowed schema")

// Validate rejects any value outside the published schema.
func (e Event) Validate() error {
	valid := e.Schema == SchemaVersion &&
		(e.Version == "other" || releaseVersion.MatchString(e.Version)) &&
		slices.Contains(osValues, e.OS) &&
		slices.Contains(archValues, e.Arch) &&
		(e.Surface == CLI || e.Surface == MCP) &&
		len(e.Command) <= maxCommandNameLength && commandName.MatchString(e.Command) &&
		slices.Contains(backendValues, e.Backend) &&
		e.OK == (e.Error == "") &&
		(e.OK || slices.Contains(errorValues, e.Error)) &&
		(e.HTTPStatus == 0 || !e.OK && e.HTTPStatus >= 100 && e.HTTPStatus <= 599) &&
		slices.Contains(durationValues, e.Duration)
	if !valid {
		return errInvalidEvent
	}
	return nil
}

// Encode returns the exact request body for a valid event.
func (e Event) Encode() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func decode(r io.Reader) (Event, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxEventBytes+1))
	if err != nil {
		return Event{}, err
	}
	if len(data) > maxEventBytes {
		return Event{}, errInvalidEvent
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var e Event
	if err := dec.Decode(&e); err != nil {
		return Event{}, err
	}
	return e, e.Validate()
}
