package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/spf13/cobra"
)

func newStrategyDeleteCmd(opts *rootOptions) *cobra.Command {
	var execute bool
	var confirm string
	cmd := &cobra.Command{
		Use:         "delete <strategy-id>",
		Short:       i18n.T("strategy.delete.short"),
		Long:        i18n.T("strategy.delete.long"),
		Annotations: mutationAnnotations("official", "securities", "financial", "irreversible"),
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
			if !execute {
				preview, err := app.tradingService.PreviewStrategyDelete(cmd.Context(), id)
				if err != nil {
					return userFacingTradingError(app.paths, err)
				}
				return output.WriteStrategyDeletePreview(cmd.OutOrStdout(), app.format, preview)
			}
			result, err := app.tradingService.DeleteStrategy(cmd.Context(), id, trading.ExecuteOptions{Execute: true, Confirm: confirm})
			if errors.Is(err, trading.ErrConfirmMismatch) {
				return explain(fmt.Errorf("confirmation token mismatch; the strategy may have changed since the preview. Nothing was deleted. Rerun `tossctl strategy delete <strategy-id>` and pass the new `--confirm` token"), err)
			}
			if err != nil {
				return userFacingTradingError(app.paths, err)
			}
			return output.WriteStrategyDeleteResult(cmd.OutOrStdout(), app.format, result)
		},
	}
	cmd.Flags().BoolVar(&execute, "execute", false, "actually delete (omit for preview + confirm token)")
	cmd.Flags().StringVar(&confirm, "confirm", "", "confirm token from the preview")
	return cmd
}
