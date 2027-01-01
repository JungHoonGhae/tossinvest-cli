package main

import (
	"fmt"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

func newStrategyCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "strategy",
		Short: i18n.T("strategy.short"),
		Long:  i18n.T("strategy.long"),
	}
	cmd.AddCommand(
		newStrategyListCmd(opts),
		newStrategyShowCmd(opts),
		newStrategyRunsCmd(opts),
		newStrategyDeleteCmd(opts),
	)
	return cmd
}

func newStrategyListCmd(opts *rootOptions) *cobra.Command {
	var filter official.StrategiesFilter
	cmd := &cobra.Command{
		Use:         "list",
		Short:       i18n.T("strategy.list.short"),
		Long:        i18n.T("strategy.list.long"),
		Annotations: map[string]string{"source": "official"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			filter.Status = strings.ToUpper(strings.TrimSpace(filter.Status))
			if filter.Status != "OPEN" && filter.Status != "CLOSED" {
				return invalidInputf("status must be OPEN or CLOSED")
			}
			if filter.Limit < 0 || filter.Limit > 100 {
				return invalidInputf("limit must be between 1 and 100, got %d", filter.Limit)
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			page, err := app.client.Strategies(cmd.Context(), filter)
			if err != nil {
				return userFacingCommandError(err)
			}
			if err := output.WriteStrategies(cmd.OutOrStdout(), app.format, page); err != nil {
				return err
			}
			if app.format == output.FormatCSV && page.HasNext && page.NextCursor != "" {
				fmt.Fprint(cmd.ErrOrStderr(), i18n.Tf("output.ledger.next", output.ForTable(output.FormatTable, page.NextCursor)))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&filter.Status, "status", "OPEN", "Strategy lifecycle group: OPEN (ACTIVE, PAUSED) or CLOSED (FINISHED, DELETED)")
	cmd.Flags().StringVar(&filter.Cursor, "cursor", "", "next_cursor from the previous page")
	cmd.Flags().IntVar(&filter.Limit, "limit", 0, "Strategies per page, 1-100 (0 = API default 20)")
	return cmd
}

func newStrategyShowCmd(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:         "show <strategy-id>",
		Short:       i18n.T("strategy.show.short"),
		Long:        i18n.T("strategy.show.long"),
		Annotations: map[string]string{"source": "official"},
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			if id == "" || id == "." || id == ".." {
				return invalidInputf("invalid strategy-id")
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			detail, err := app.client.Strategy(cmd.Context(), id)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteStrategy(cmd.OutOrStdout(), app.format, detail)
		},
	}
}

func newStrategyRunsCmd(opts *rootOptions) *cobra.Command {
	var filter official.StrategyRunsFilter
	cmd := &cobra.Command{
		Use:         "runs <strategy-id>",
		Short:       i18n.T("strategy.runs.short"),
		Long:        i18n.T("strategy.runs.long"),
		Annotations: map[string]string{"source": "official"},
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			if id == "" || id == "." || id == ".." {
				return invalidInputf("invalid strategy-id")
			}
			if filter.Limit < 0 || filter.Limit > 100 {
				return invalidInputf("limit must be between 1 and 100, got %d", filter.Limit)
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			page, err := app.client.StrategyRuns(cmd.Context(), id, filter)
			if err != nil {
				return userFacingCommandError(err)
			}
			if err := output.WriteStrategyRuns(cmd.OutOrStdout(), app.format, page); err != nil {
				return err
			}
			if app.format == output.FormatCSV && page.HasNext && page.NextCursor != "" {
				fmt.Fprint(cmd.ErrOrStderr(), i18n.Tf("output.ledger.next", output.ForTable(output.FormatTable, page.NextCursor)))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&filter.TriggeredOnly, "triggered-only", false, "Only return runs that triggered orders")
	cmd.Flags().StringVar(&filter.Cursor, "cursor", "", "next_cursor from the previous page")
	cmd.Flags().IntVar(&filter.Limit, "limit", 0, "Runs per page, 1-100 (0 = API default 20)")
	return cmd
}
