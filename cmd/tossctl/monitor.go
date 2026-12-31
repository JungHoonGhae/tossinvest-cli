package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/monitor"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/spf13/cobra"
)

func newMonitorCmd(opts *rootOptions) *cobra.Command {
	var quiet, saveBaseline bool
	cmd := &cobra.Command{
		Use:   "monitor",
		Short: i18n.T("monitor.short"),
	}

	apiCmd := &cobra.Command{
		Use:         "api",
		Short:       i18n.T("monitor.api.short"),
		Annotations: map[string]string{"source": "wts"},
		Long:        i18n.T("monitor.api.long"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			if app.session == nil {
				return explain(errors.New("no active session; run `tossctl auth login` first"), session.ErrNoSession)
			}

			baselinePath := filepath.Join(app.paths.ConfigDir, monitor.BaselineFile)
			baseline, err := monitor.LoadBaseline(baselinePath)
			if err != nil {
				return err
			}

			results := monitor.Run(cmd.Context(), app.session, enabledExperiments(app.config)...)
			compared := baseline.Compare(results)
			saved := 0
			if saveBaseline {
				if baseline == nil {
					baseline = &monitor.Baseline{}
				}
				if saved = baseline.Learn(results); saved > 0 {
					if err := baseline.Save(baselinePath); err != nil {
						return fmt.Errorf("saving the response-shape baseline: %w", err)
					}
				}
			} else {
				failOnShapeChanges(results)
			}

			if app.format == output.FormatJSON {
				if err := output.WriteJSON(cmd.OutOrStdout(), newMonitorReport(results, quiet, compared, saved)); err != nil {
					return err
				}
			} else {
				printResults(cmd.OutOrStdout(), cmd.OutOrStderr(), results, quiet)
				printShapeSummary(cmd.OutOrStdout(), results, compared)
				switch {
				case saveBaseline && saved == 0:
					fmt.Fprint(cmd.OutOrStdout(), i18n.T("monitor.shape.nothingSaved"))
				case saveBaseline:
					fmt.Fprintf(cmd.OutOrStdout(), i18n.T("monitor.shape.saved"), saved, baselinePath)
				case baseline == nil && !quiet:
					fmt.Fprint(cmd.OutOrStdout(), i18n.T("monitor.shape.noBaseline"))
				}
			}
			for _, r := range results {
				if !r.OK && !r.Skipped {
					if jsonErrorsRequested(os.Getenv) {
						writeJSONError(cmd.ErrOrStderr(), describeFailure(cmd, probeFailure(results), true))
					}
					os.Exit(1)
				}
			}
			return nil
		},
	}
	apiCmd.Flags().BoolVar(&quiet, "quiet", false, "Only print failed probes")
	apiCmd.Flags().BoolVar(&saveBaseline, "save-baseline", false, i18n.T("monitor.api.flag.saveBaseline"))

	cmd.AddCommand(apiCmd)
	return cmd
}

// probeFailure sums up failed probes as one error. A rejected session is named
// because it fails every account-scoped probe at once.
func probeFailure(results []monitor.Result) error {
	failed := 0
	var cause error
	for _, r := range results {
		if r.OK || r.Skipped {
			continue
		}
		failed++
		if cause == nil && (r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden) {
			cause = &tossclient.AuthError{StatusCode: r.Status}
		}
	}
	err := fmt.Errorf("%d of %d API probes failed", failed, len(results))
	if cause == nil {
		return err
	}
	return explain(err, cause)
}

func printResults(stdout, stderr io.Writer, results []monitor.Result, quiet bool) {
	pass, fail, skipped := 0, 0, 0
	for _, r := range results {
		if r.Skipped {
			skipped++
		} else if r.OK {
			pass++
		} else {
			fail++
		}
	}
	if !quiet {
		for _, r := range results {
			if r.OK {
				fmt.Fprintf(stdout, "  ✓ %s — status=%d (%dms)\n", r.Probe.Name, r.Status, r.Duration.Milliseconds())
				printChanges(stdout, r.Changes)
			} else if r.Skipped {
				fmt.Fprintf(stdout, "  - %s — %s\n", r.Probe.Name, r.Detail)
			}
		}
	}
	authFailures := 0
	for _, r := range results {
		if !r.OK && !r.Skipped {
			fmt.Fprintf(stderr, "  ✗ %s — status=%d: %s\n", r.Probe.Name, r.Status, r.Detail)
			printChanges(stderr, r.Changes)
			if r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden {
				authFailures++
			}
		}
	}
	fmt.Fprintf(stdout, "\n%d passed, %d failed, %d skipped\n", pass, fail, skipped)

	// One expired session knocks out every account-scoped probe at once. Without
	// this line the output is N separate 401s, which reads as "Toss broke N
	// endpoints" — the opposite of the truth, and an expensive thing to chase.
	// The typed clients say this via internal/client's auth-error mapping, but
	// probes deliberately bypass the typed client, so nothing else says it here.
	if authFailures > 0 {
		fmt.Fprintf(stderr,
			"\n⚠ %d of %d failures are 401/403 — likely one expired session, not %d broken endpoints.\n"+
				"  Check with `tossctl auth status`; renew with `tossctl auth extend` or `tossctl auth login`.\n",
			authFailures, fail, authFailures)
	}
}

// failOnShapeChanges fails probes whose response lost a field or changed a
// type. Empty fields and lists can be normal and never fail a probe.
func failOnShapeChanges(results []monitor.Result) {
	for i := range results {
		if changed, _ := countChanges(results[i].Changes); changed > 0 && results[i].OK {
			results[i].OK = false
			results[i].Detail = "response shape differs from the saved baseline"
		}
	}
}

func countChanges(changes []monitor.Change) (changed, review int) {
	for _, c := range changes {
		if c.Level == monitor.LevelChanged {
			changed++
		} else {
			review++
		}
	}
	return changed, review
}

func printChanges(w io.Writer, changes []monitor.Change) {
	for _, c := range changes {
		fmt.Fprintf(w, "      [%s] %s: %s (%s → %s)\n", i18n.T("monitor.shape.level."+c.Level), c.Path,
			i18n.T("monitor.shape.change."+c.Kind), strings.Join(c.Was, "|"), strings.Join(c.Now, "|"))
	}
}

func printShapeSummary(w io.Writer, results []monitor.Result, compared int) {
	changed, review := countResultChanges(results)
	if changed+review == 0 {
		return
	}
	fmt.Fprintf(w, i18n.T("monitor.shape.summary"), compared, changed, review)
	fmt.Fprintln(w, "  "+i18n.T("monitor.shape.next"))
}

func countResultChanges(results []monitor.Result) (changed, review int) {
	for _, r := range results {
		c, v := countChanges(r.Changes)
		changed, review = changed+c, review+v
	}
	return changed, review
}

// monitorReport is `monitor api --output json`. It carries field names and
// kinds, never response values.
type monitorReport struct {
	OK             bool                 `json:"ok"`
	Passed         int                  `json:"passed"`
	Failed         int                  `json:"failed"`
	Skipped        int                  `json:"skipped"`
	ShapesCompared int                  `json:"shapes_compared"`
	ShapesSaved    int                  `json:"shapes_saved,omitempty"`
	Probes         []monitorProbeReport `json:"probes"`
	Next           string               `json:"next,omitempty"`
}

type monitorProbeReport struct {
	Name    string           `json:"name"`
	OK      bool             `json:"ok"`
	Skipped bool             `json:"skipped,omitempty"`
	Status  int              `json:"status,omitempty"`
	Detail  string           `json:"detail,omitempty"`
	Changes []monitor.Change `json:"changes,omitempty"`
}

func newMonitorReport(results []monitor.Result, quiet bool, compared, saved int) monitorReport {
	report := monitorReport{OK: true, ShapesCompared: compared, ShapesSaved: saved, Probes: []monitorProbeReport{}}
	for _, r := range results {
		switch {
		case r.Skipped:
			report.Skipped++
		case r.OK:
			report.Passed++
		default:
			report.Failed++
			report.OK = false
		}
		if quiet && (r.OK || r.Skipped) {
			continue
		}
		report.Probes = append(report.Probes, monitorProbeReport{
			Name: r.Probe.Name, OK: r.OK, Skipped: r.Skipped, Status: r.Status, Detail: r.Detail, Changes: r.Changes,
		})
	}
	if changed, review := countResultChanges(results); changed+review > 0 {
		report.Next = i18n.T("monitor.shape.next")
	}
	return report
}
