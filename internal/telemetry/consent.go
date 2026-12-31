package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/atomicfile"
)

// ConsentVersion is what the user agreed to. Raising it turns telemetry off for
// everyone who accepted an older version until they are asked again; a refusal
// stays a refusal.
//
// It is still 1 after the purpose, retention, and processors were added to the
// question: no release before that had a collector, so nobody could have accepted
// the shorter text.
const ConsentVersion = 1

// The choice lives in its own file so that answering the question never
// rewrites config.json, which holds the trading gates.
const consentFile = "telemetry.json"

type consent struct {
	Enabled        bool `json:"enabled"`
	ConsentVersion int  `json:"consent_version"`
}

// Reason explains why telemetry is on or off.
type Reason string

const (
	ReasonNoCollector Reason = "no_collector" // this build has nowhere to send
	ReasonDoNotTrack  Reason = "do_not_track" // DO_NOT_TRACK
	ReasonEnv         Reason = "env"          // TOSSCTL_NO_TELEMETRY
	ReasonCI          Reason = "ci"           // CI
	ReasonNotAsked    Reason = "not_asked"    // no answer yet, or an outdated yes
	ReasonDeclined    Reason = "declined"     // the user said no
	ReasonUnreadable  Reason = "unreadable"   // the choice file cannot be read
	ReasonAccepted    Reason = "accepted"     // the user said yes
	EnvDisable               = "TOSSCTL_NO_TELEMETRY"
	EnvPreview               = "TOSSCTL_TELEMETRY_PREVIEW"
)

type State struct {
	Enabled bool   `json:"enabled"`
	Reason  Reason `json:"reason"`
}

func ConsentPath(configDir string) string { return filepath.Join(configDir, consentFile) }

// Resolve decides whether an event may be sent. Every off switch outranks a
// stored yes, and every doubt resolves to off.
func Resolve(configDir string, getenv func(string) string) State {
	switch {
	case !Configured():
		return State{Reason: ReasonNoCollector}
	case envSet(getenv("DO_NOT_TRACK")):
		return State{Reason: ReasonDoNotTrack}
	case envSet(getenv(EnvDisable)):
		return State{Reason: ReasonEnv}
	case envSet(getenv("CI")):
		return State{Reason: ReasonCI}
	}
	data, err := os.ReadFile(ConsentPath(configDir))
	if errors.Is(err, os.ErrNotExist) {
		return State{Reason: ReasonNotAsked}
	}
	var c consent
	if err != nil || json.Unmarshal(data, &c) != nil {
		return State{Reason: ReasonUnreadable}
	}
	switch {
	case !c.Enabled:
		return State{Reason: ReasonDeclined}
	case c.ConsentVersion != ConsentVersion:
		return State{Reason: ReasonNotAsked}
	}
	return State{Enabled: true, Reason: ReasonAccepted}
}

// SaveChoice records the user's answer.
func SaveChoice(configDir string, enabled bool) error {
	data, err := json.Marshal(consent{Enabled: enabled, ConsentVersion: ConsentVersion})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(ConsentPath(configDir), append(data, '\n'), 0o600)
}

// PreviewRequested reports whether events should be printed instead of sent.
func PreviewRequested(getenv func(string) string) bool { return envSet(getenv(EnvPreview)) }

func envSet(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false":
		return false
	}
	return true
}
