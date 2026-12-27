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

func newTransactionsCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "transactions",
		Short: i18n.T("transactions.short"),
		Long:  i18n.T("transactions.long"),
	}

	cmd.AddCommand(newTransactionsListCmd(opts))
	cmd.AddCommand(newTransactionsOverviewCmd(opts))
	cmd.AddCommand(newTransactionsLedgerCmd(opts))
	return cmd
}

type transactionsListFlags struct {
	market    string
	fromStr   string
	toStr     string
	filter    string
	size      int
	number    int
	all       bool
	pageLimit int
}

func newTransactionsListCmd(opts *rootOptions) *cobra.Command {
	flags := &transactionsListFlags{}
	cmd := &cobra.Command{
		Use:         "list",
		Short:       i18n.T("transactions.list.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}

			to, err := parseTransactionDate(flags.toStr, time.Now().In(tossclient.KoreaLocation))
			if err != nil {
				return fmt.Errorf("invalid --to: %w", err)
			}
			from, err := parseTransactionDate(flags.fromStr, to.AddDate(0, 0, -30))
			if err != nil {
				return fmt.Errorf("invalid --from: %w", err)
			}

			ctx := cmd.Context()
			var items []domain.Transaction
			notice := ""
			if flags.all {
				list, err := app.client.ListAllTransactions(ctx, flags.market, from, to, flags.filter, flags.size, flags.pageLimit)
				if err != nil {
					return userFacingCommandError(err)
				}
				items = list.Items
				switch list.Incomplete {
				case domain.TransactionsPageLimit:
					notice = i18n.Tf("output.transactions.incomplete.pageLimit", list.OldestDate)
				case domain.TransactionsBusyDay:
					notice = i18n.Tf("output.transactions.incomplete.busyDay", list.OldestDate)
				case domain.TransactionsNoDate:
					notice = i18n.T("output.transactions.incomplete.noDate")
				}
			} else {
				page, err := app.client.ListTransactions(ctx, flags.market, from, to, flags.filter, flags.size, flags.number)
				if err != nil {
					return userFacingCommandError(err)
				}
				items = page.Items
				if !page.LastPage {
					notice = i18n.T("output.transactions.next")
				}
			}

			if err := output.WriteTransactions(cmd.OutOrStdout(), app.format, items); err != nil {
				return err
			}
			// JSON and CSV are bare lists, so say on stderr that rows are missing.
			fmt.Fprint(cmd.ErrOrStderr(), notice)
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.market, "market", "kr", "Market: kr or us")
	cmd.Flags().StringVar(&flags.fromStr, "from", "", "Start date YYYY-MM-DD (default: to - 30 days)")
	cmd.Flags().StringVar(&flags.toStr, "to", "", "End date YYYY-MM-DD (default: today)")
	cmd.Flags().StringVar(&flags.filter, "filter", "all", "Filter: all|trade|cash|inout|cash-alt or 0|1|2|3|6")
	cmd.Flags().IntVar(&flags.size, "size", tossclient.TransactionsDefaultPageSize, "Page size")
	cmd.Flags().IntVar(&flags.number, "number", 0, "Page index (0-based); ignored when --all")
	cmd.Flags().BoolVar(&flags.all, "all", false, "Page through automatically until last page")
	cmd.Flags().IntVar(&flags.pageLimit, "page-limit", tossclient.TransactionsDefaultPageLimit, "Max pages when --all is set")
	return cmd
}

func newTransactionsOverviewCmd(opts *rootOptions) *cobra.Command {
	var market string
	cmd := &cobra.Command{
		Use:         "overview",
		Short:       i18n.T("transactions.overview.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			overview, err := app.client.GetTransactionsOverview(cmd.Context(), market)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteTransactionsOverview(cmd.OutOrStdout(), app.format, overview)
		},
	}
	cmd.Flags().StringVar(&market, "market", "kr", "Market: kr or us")
	return cmd
}

// newTransactionsLedgerCmd exposes the official Open API ledger.
//
// Its own command rather than a --source on `transactions list`: the two lists
// differ in date basis (settlement vs transaction date), market split, filter
// vocabulary, paging and fields, so the same flags would mean different things.
// It returns one page; follow next_cursor while has_next.
func newTransactionsLedgerCmd(opts *rootOptions) *cobra.Command {
	var filter official.TransactionsFilter
	cmd := &cobra.Command{
		Use:         "ledger",
		Short:       i18n.T("transactions.ledger.short"),
		Long:        i18n.T("transactions.ledger.long"),
		Annotations: map[string]string{"source": "official"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			page, err := app.client.TransactionLedger(cmd.Context(), filter)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteLedgerTransactions(cmd.OutOrStdout(), app.format, page)
		},
	}
	cmd.Flags().StringSliceVar(&filter.Types, "type", nil, "Transaction types, comma-separated OR filter: "+strings.Join(official.TransactionTypes, ","))
	cmd.Flags().StringVar(&filter.From, "from", "", "Settlement date from YYYY-MM-DD, KST (default: no lower bound)")
	cmd.Flags().StringVar(&filter.To, "to", "", "Settlement date to YYYY-MM-DD, KST; unsettled trades match by expected settlement date (default: no upper bound)")
	cmd.Flags().StringVar(&filter.Cursor, "cursor", "", "next_cursor from the previous page; keep the same filters")
	cmd.Flags().IntVar(&filter.Limit, "limit", 0, "Rows per page, 1-100 (0 = API default 20)")
	return cmd
}

func parseTransactionDate(value string, fallback time.Time) (time.Time, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return fallback, nil
	}
	return time.ParseInLocation("2006-01-02", v, tossclient.KoreaLocation)
}
