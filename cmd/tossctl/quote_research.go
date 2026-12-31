package main

import (
	"strings"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

// newStockResearchCmds returns `quote news`, `quote filings` and
// `quote target-price`: Korean stocks only, WTS only, read-only.
func newStockResearchCmds(opts *rootOptions) []*cobra.Command {
	return []*cobra.Command{
		newStockListCmd(opts, "news", tossclient.DefaultStockNewsSize, func(app *appContext, cmd *cobra.Command, symbol string, page, size int) error {
			data, err := app.client.GetStockNews(cmd.Context(), symbol, page, size)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteStockNews(cmd.OutOrStdout(), app.format, data)
		}),
		newStockListCmd(opts, "filings", tossclient.DefaultStockFilingsSize, func(app *appContext, cmd *cobra.Command, symbol string, page, size int) error {
			data, err := app.client.GetStockFilings(cmd.Context(), symbol, page, size)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteStockFilings(cmd.OutOrStdout(), app.format, data)
		}),
		{
			Use:         "target-price <symbol or name>",
			Short:       i18n.T("quote.target-price.short"),
			Long:        i18n.T("quote.target-price.long"),
			Args:        cobra.MinimumNArgs(1),
			Annotations: map[string]string{"source": "wts", "domain": "securities"},
			RunE: func(cmd *cobra.Command, args []string) error {
				app, err := newAppContext(opts)
				if err != nil {
					return err
				}
				data, err := app.client.GetStockTargetPrice(cmd.Context(), strings.Join(args, " "))
				if err != nil {
					return userFacingCommandError(err)
				}
				return output.WriteStockTargetPrice(cmd.OutOrStdout(), app.format, data)
			},
		},
	}
}

func newStockListCmd(opts *rootOptions, name string, defaultSize int, run func(*appContext, *cobra.Command, string, int, int) error) *cobra.Command {
	var page, size int
	cmd := &cobra.Command{
		Use:         name + " <symbol or name>",
		Short:       i18n.T("quote." + name + ".short"),
		Long:        i18n.T("quote." + name + ".long"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts", "domain": "securities"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := tossclient.ValidateStockListPage(page, size); err != nil {
				return invalidInput(err)
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			return run(app, cmd, strings.Join(args, " "), page, size)
		},
	}
	cmd.Flags().IntVar(&page, "page", 1, "page number, 1-based")
	cmd.Flags().IntVar(&size, "size", defaultSize, "items per page (1-20)")
	return cmd
}
