package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

// 실시간 웹소켓 구독. 프로토콜이 **한 연결에 배열 하나(선언형 full-replace)** 라서
// 커맨드도 채널별로 쪼개지 않고 하나로 둔다 — 여러 채널을 한 번에 선언하면 연결·
// keepalive·재연결이 한 벌로 끝난다. 스펙: docs/migration/asyncapi.latest.json.
func newStreamCmd(opts *rootOptions) *cobra.Command {
	var req streamRequest

	cmd := &cobra.Command{
		Use:         "stream",
		Short:       i18n.T("stream.short"),
		Long:        i18n.T("stream.long"),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			client := app.client.Official()
			if client == nil {
				return explain(fmt.Errorf("stream requires official Open API credentials; run `tossctl openapi login` first"), hybrid.ErrOfficialAccessRequired)
			}

			// JSON 라인이 스트림의 기본 출력이라, 전역 기본값(table)이 아니라
			// 사용자가 직접 고른 경우에만 표로 바꾼다.
			req.table = cmd.Flags().Changed("output") && app.format == output.FormatTable

			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return runStream(ctx, client, req, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}

	cmd.Flags().StringSliceVar(&req.trade, "trade", nil, "Symbols to stream executions for (comma separated)")
	cmd.Flags().StringSliceVar(&req.orderbook, "orderbook", nil, "Symbols to stream the order book for (comma separated)")
	cmd.Flags().BoolVar(&req.order, "order", false, "Stream your own order events for every account")
	cmd.Flags().BoolVar(&req.conditionalOrder, "conditional-order", false, "Stream your own conditional order events for every account")
	cmd.Flags().BoolVar(&req.retry, "retry", true, "Auto-reconnect with exponential backoff and re-declare subscriptions")

	return cmd
}

// streamRequest is what one `stream` run subscribes to and how it prints.
type streamRequest struct {
	trade, orderbook        []string
	order, conditionalOrder bool
	retry                   bool
	table                   bool // conditional-order events as rows instead of JSON lines
}

func runStream(ctx context.Context, client *official.Client, req streamRequest, out, errOut io.Writer) error {
	var orderAccounts, conditionalAccounts []string
	if req.order || req.conditionalOrder {
		// personal 채널의 code 는 계좌번호가 아니라 accountSeq 이고, 숫자를
		// 문자열로 넣어야 한다.
		list, err := client.Accounts(ctx)
		if err != nil {
			return fmt.Errorf("resolving accounts for order stream: %w", err)
		}
		for _, a := range list {
			// domain.Account.ID 가 곧 accountSeq 다 (adaptAccounts 참고).
			if req.order {
				orderAccounts = append(orderAccounts, a.ID)
			}
			if req.conditionalOrder {
				conditionalAccounts = append(conditionalAccounts, a.ID)
			}
		}
	}

	subs := official.StreamSubscriptions(req.trade, req.orderbook, orderAccounts, conditionalAccounts)
	if len(subs) == 0 {
		return invalidInputf("nothing to subscribe: pass --trade, --orderbook, --order or --conditional-order")
	}

	handler := newStreamPrinter(req, out, errOut)
	var err error
	if req.retry {
		err = client.StreamWithRetry(ctx, subs, handler, func(format string, args ...any) {
			fmt.Fprintf(errOut, format+"\n", args...)
		})
	} else {
		err = client.Stream(ctx, subs, handler)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// newStreamPrinter writes every frame to out as received (one JSON line each)
// and, for the conditional-order channel, tells the user on errOut what the
// frames alone do not: that an account was refused, or that events were lost.
func newStreamPrinter(req streamRequest, out, errOut io.Writer) func(official.StreamFrame) {
	enc := json.NewEncoder(out)
	connected, headerDone := false, false
	return func(f official.StreamFrame) {
		if event, ok := f.ConditionalOrderEvent(); ok && req.table {
			if !headerDone {
				headerDone = true
				fmt.Fprintf(out, conditionalEventRow, "EVENT", "STATUS", "SYMBOL", "TYPE", "QTY", "FIRST", "SECOND", "ID")
			}
			o := event.Order
			second := "-"
			if o.Second != nil {
				second = streamLeg(*o.Second)
			}
			fmt.Fprintf(out, conditionalEventRow, event.Event, o.Status, o.Symbol, o.Type,
				strconv.FormatFloat(o.Quantity, 'f', -1, 64), streamLeg(o.First), second, o.ID)
		} else {
			_ = enc.Encode(f)
		}

		if !req.conditionalOrder || f.Type != "subscriptions" {
			return
		}
		for _, r := range f.Rejected {
			if official.IsConditionalOrderTopic(r.Target) {
				fmt.Fprintf(errOut, i18n.T("stream.msg.conditionalRejected"), r.Target, r.Code, r.Message)
			}
		}
		// The server acknowledges the declaration once per connection, so a
		// second one means we reconnected. It does not resend what was missed.
		if connected {
			fmt.Fprint(errOut, i18n.T("stream.msg.conditionalResync"))
		}
		connected = true
	}
}

const conditionalEventRow = "%-10s %-10s %-8s %-7s %-8s %-28s %-28s %s\n"

// streamLeg is one watch condition as "SELL@80000 WATCHING".
func streamLeg(c domain.ConditionalOrderCondition) string {
	trigger := strconv.FormatFloat(c.TriggerPrice, 'f', -1, 64)
	if c.TriggerPrice == 0 && c.TargetProfitRate != 0 {
		trigger = strconv.FormatFloat(c.TargetProfitRate, 'f', -1, 64) + "%"
	}
	return c.OrderSide + "@" + trigger + " " + c.Status
}
