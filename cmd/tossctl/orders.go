package main

import (
	"fmt"
	"strings"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

func newOrdersCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "orders",
		Short: i18n.T("orders.short"),
	}

	var completedMarket string
	var completedAllDates bool
	var completedSize, completedPage int
	cmd.AddCommand(
		&cobra.Command{
			Use:         "list",
			Short:       i18n.T("orders.list.short"),
			Annotations: map[string]string{"source": "wts"},
			RunE: func(cmd *cobra.Command, _ []string) error {
				app, err := newAppContext(opts)
				if err != nil {
					return err
				}

				orders, err := app.client.ListPendingOrders(cmd.Context())
				if err != nil {
					return userFacingCommandError(err)
				}

				return output.WriteOrders(cmd.OutOrStdout(), app.format, orders)
			},
		},
	)

	completedCmd := &cobra.Command{
		Use:         "completed",
		Short:       i18n.T("orders.completed.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}

			now := time.Now().In(tossclient.KoreaLocation)
			from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
			var page domain.OrderList
			if completedAllDates {
				page, err = app.client.ListCompletedOrdersAllDates(cmd.Context(), completedMarket, completedSize, completedPage)
			} else {
				if completedSize < 1 || completedPage < 1 {
					return invalidInputf("size and page must be positive")
				}
				page, err = app.client.ListCompletedOrdersRange(cmd.Context(), completedMarket, from, now, completedSize, completedPage)
			}
			if err != nil {
				return userFacingCommandError(err)
			}
			if err := output.WriteCompletedOrders(cmd.OutOrStdout(), app.format, page.Orders); err != nil {
				return err
			}
			// JSON and CSV are bare order lists, so say on stderr that more follow.
			if page.HasNext {
				fmt.Fprint(cmd.ErrOrStderr(), i18n.Tf("output.orders.completed.next", completedPage+1))
			}
			return nil
		},
	}
	completedCmd.Flags().StringVar(&completedMarket, "market", "all", "Completed-history market filter: all, us, kr")
	completedCmd.Flags().BoolVar(&completedAllDates, "all-dates", false, "Read history across all dates, including canceled orders (default: current month)")
	completedCmd.Flags().IntVar(&completedSize, "size", 50, "Orders per page (all-dates: 1–100)")
	completedCmd.Flags().IntVar(&completedPage, "page", 1, "Page number, 1-based (all-dates: 1–100; reads preceding pages for cursors)")
	cmd.AddCommand(completedCmd)
	cmd.AddCommand(newOrdersOfficialCmd(opts))

	return cmd
}

// newOrdersOfficialCmd exposes the official Open API order list.
//
// Its own command rather than a fallback inside `list`/`completed`: the status
// vocabulary, order ids and covered order types differ from the web session, so
// a silent switch could show a filled order as something else. It returns one
// page; follow next_cursor while has_next.
func newOrdersOfficialCmd(opts *rootOptions) *cobra.Command {
	var filter official.OrdersFilter
	cmd := &cobra.Command{
		Use:         "official",
		Short:       i18n.T("orders.official.short"),
		Long:        i18n.T("orders.official.long"),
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
			page, err := app.client.OfficialOrders(cmd.Context(), filter)
			if err != nil {
				return userFacingCommandError(err)
			}
			if err := output.WriteOfficialOrders(cmd.OutOrStdout(), app.format, page); err != nil {
				return err
			}
			// CSV rows cannot carry the cursor, so say on stderr that more follow.
			if app.format == output.FormatCSV && page.HasNext {
				fmt.Fprint(cmd.ErrOrStderr(), i18n.Tf("output.ledger.next", output.ForTable(output.FormatTable, page.NextCursor)))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&filter.Status, "status", "OPEN", "Order group: OPEN (in progress) or CLOSED (finished)")
	cmd.Flags().StringVar(&filter.Symbol, "symbol", "", "Only this symbol, e.g. 005930 or AAPL")
	cmd.Flags().StringVar(&filter.From, "from", "", "Order date from YYYY-MM-DD, KST (default: no lower bound)")
	cmd.Flags().StringVar(&filter.To, "to", "", "Order date to YYYY-MM-DD, KST (default: no upper bound)")
	cmd.Flags().StringVar(&filter.Cursor, "cursor", "", "next_cursor from the previous page, CLOSED only; keep the same filters")
	cmd.Flags().IntVar(&filter.Limit, "limit", 0, "Orders per page, 1-100, CLOSED only (0 = API default 20)")
	return cmd
}
