package hybrid

// broker.go implements the order-mutation (write) side of the hybrid router.
//
// SAFETY-CRITICAL — the cardinal rule is NO DOUBLE ORDER EXECUTION. Unlike the
// read overrides in client.go (which freely fall back official -> WTS), order
// writes NEVER cross-retry on the other backend. A write is routed to exactly
// one backend up front; if that backend errors, we return the error with
// guidance and stop. Retrying the other backend could submit a second live
// order for an order that is already in flight at the brokerage.
//
// Routing:
//   - PlacePendingOrder: WTS when off==nil, preference is WTS, or the intent is a
//     WTS-unique capability (see officialEligiblePlace); otherwise official.
//   - Cancel/Amend: WTS when off==nil or preference is WTS; otherwise official.
//   - GetOrderAvailableActions: follows the same Cancel/Amend routing — skips WTS
//     when routing to official (which validates cancellability server-side), and
//     delegates to WTS only when the mutation itself runs on WTS.

import (
	"context"
	"fmt"
	"io"

	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// officialOrderer is the subset of *official.Client the broker depends on. It
// exists so tests can substitute a fake without live HTTP; *official.Client
// satisfies it. Keeping it an interface (rather than the concrete type) is the
// only reason the double-order guard is unit-testable.
type officialOrderer interface {
	PlaceOrder(ctx context.Context, intent orderintent.PlaceIntent) (trading.MutationResult, error)
	CancelOrder(ctx context.Context, intent orderintent.CancelIntent) (trading.MutationResult, error)
	ModifyOrder(ctx context.Context, intent orderintent.AmendIntent) (trading.MutationResult, error)
}

// hybridBroker routes order mutations between the official Open API and the WTS
// web session. It implements trading.Broker.
type hybridBroker struct {
	wts    trading.Broker
	off    officialOrderer
	pol    Policy
	stderr io.Writer
}

// Broker returns a trading.Broker that routes mutations per the client's policy.
// c.Client is the embedded WTS client, which already implements trading.Broker.
//
// The nil handling is deliberate: assigning a nil *official.Client straight into
// an interface field yields a NON-nil interface holding a nil pointer, which
// would defeat every `off == nil` check below. We convert explicitly so a
// missing official client really reads as nil.
func (c *Client) Broker() trading.Broker {
	var off officialOrderer
	if c.off != nil {
		off = c.off
	}
	return &hybridBroker{wts: c.Client, off: off, pol: c.pol, stderr: c.stderr}
}

// PlacePendingOrder routes a new order to exactly one backend. On official
// failure it does NOT fall back to WTS — the order may already be live at the
// brokerage, so a retry risks a duplicate. The wrapped error tells the user to
// verify acceptance via `tossctl orders official` before retrying.
func (b *hybridBroker) PlacePendingOrder(ctx context.Context, intent orderintent.PlaceIntent) (trading.MutationResult, error) {
	if b.pol.mutationPath(b.off != nil, &intent) == mutationWTS {
		return b.wts.PlacePendingOrder(ctx, intent)
	}
	res, err := b.off.PlaceOrder(ctx, intent)
	if err != nil {
		return trading.MutationResult{}, fmt.Errorf("공식 경로 주문 실패 — 중복 주문 방지를 위해 웹 세션으로 자동 재시도하지 않습니다. `tossctl orders official` (미체결)과 `tossctl orders official --status CLOSED` (종료)로 접수 여부를 확인한 뒤 다시 시도하세요: %w", err)
	}
	return res, nil
}

// CancelPendingOrder routes by config only (no intent eligibility to judge).
// No cross-fallback on official failure.
func (b *hybridBroker) CancelPendingOrder(ctx context.Context, intent orderintent.CancelIntent) (trading.MutationResult, error) {
	if b.pol.mutationPath(b.off != nil, nil) == mutationWTS {
		return b.wts.CancelPendingOrder(ctx, intent)
	}
	res, err := b.off.CancelOrder(ctx, intent)
	if err != nil {
		return trading.MutationResult{}, fmt.Errorf("공식 경로 취소 실패 — 중복 처리 방지를 위해 웹 세션으로 자동 재시도하지 않습니다. `tossctl orders official` (미체결)과 `tossctl orders official --status CLOSED` (종료)로 상태를 확인한 뒤 다시 시도하세요: %w", err)
	}
	return res, nil
}

// AmendPendingOrder routes by config only. No cross-fallback on official failure.
func (b *hybridBroker) AmendPendingOrder(ctx context.Context, intent orderintent.AmendIntent) (trading.MutationResult, error) {
	if b.pol.mutationPath(b.off != nil, nil) == mutationWTS {
		return b.wts.AmendPendingOrder(ctx, intent)
	}
	res, err := b.off.ModifyOrder(ctx, intent)
	if err != nil {
		return trading.MutationResult{}, fmt.Errorf("공식 경로 정정 실패 — 중복 처리 방지를 위해 웹 세션으로 자동 재시도하지 않습니다. `tossctl orders official` (미체결)과 `tossctl orders official --status CLOSED` (종료)로 상태를 확인한 뒤 다시 시도하세요: %w", err)
	}
	return res, nil
}

// GetOrderAvailableActions follows the same Cancel/Amend routing policy.
// The official Open API has no available-actions pre-check — its cancel and
// modify endpoints validate cancellability server-side — so when routing to
// official, return an empty set without touching the WTS web session (matching
// ops.OfficialBroker). On the WTS path, delegate to the WTS pre-check.
func (b *hybridBroker) GetOrderAvailableActions(ctx context.Context, orderID string) (map[string]any, error) {
	if b.pol.mutationPath(b.off != nil, nil) == mutationOfficial {
		return map[string]any{}, nil
	}
	return b.wts.GetOrderAvailableActions(ctx, orderID)
}

// officialEligiblePlace reports whether the official Open API can serve this
// place intent. It returns false (→ WTS) only for orders the official path
// cannot do: KRW-settlement US orders are a WTS-unique capability — the
// official API prices US fractional-buy amounts and US limit prices in USD
// and converts nothing, while WTS converts KRW at request time. Everything
// else — KR orders, USD-settled US orders, and share-quantity US market
// orders (no currency value transmitted) — is eligible. When genuinely
// unsure, the safe default is false (WTS is the proven path).
func officialEligiblePlace(intent orderintent.PlaceIntent) bool {
	if intent.CurrencyMode == "KRW" {
		if intent.Fractional {
			return false
		}
		if intent.Market == "us" && intent.OrderType == "limit" {
			return false
		}
	}
	return true
}
