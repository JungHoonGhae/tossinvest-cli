package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
	tradingflow "github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type pendingOrderDetails struct {
	OrderID            string
	OrderNo            string
	OrderedDate        string
	StockCode          string
	TradeType          string
	OrderPrice         float64
	OrderUSDPrice      float64
	Quantity           float64
	PendingQuantity    float64
	OrderPriceTypeCode string
	IsFractionalOrder  bool
	IsAfterMarketOrder bool
}

type stockPriceMetadata struct {
	Close        float64
	CloseKRW     float64
	ExchangeRate float64
}

type mutationEnvelope[T any] struct {
	Result T `json:"result"`
}

type authRequiredResult struct {
	Required    bool `json:"required"`
	SimpleTrade bool `json:"simpleTrade"`
	Verifier    any  `json:"verifier"`
}

type placePreparedOrderInfo struct {
	NeedExchange float64 `json:"needExchange"`
}

type placePrepareResult struct {
	OrderKey          string                 `json:"orderKey"`
	AuthRequired      authRequiredResult     `json:"authRequired"`
	PreparedOrderInfo placePreparedOrderInfo `json:"preparedOrderInfo"`
}

type cancelPrepareResult struct {
	DelayCancelExchange bool               `json:"delayCancelExchange"`
	OrderKey            string             `json:"orderKey"`
	AuthRequired        authRequiredResult `json:"authRequired"`
}

type cancelResult struct {
	Message   string `json:"message"`
	OrderDate string `json:"orderDate"`
	OrderNo   any    `json:"orderNo"`
	OrderID   string `json:"orderId"`
	UUID      string `json:"uuid"`
	Modulus   string `json:"modulus"`
	Exponent  string `json:"exponent"`
	Keyboard  string `json:"keyboard"`
}

type tradingSettingToggleEnvelope struct {
	Result struct {
		CategoryName string `json:"categoryName"`
		TurnedOn     bool   `json:"turnedOn"`
	} `json:"result"`
}

type exchangeQuoteForBuyEnvelope struct {
	Result struct {
		RateQuoteID      string  `json:"rateQuoteId"`
		BuyCurrency      string  `json:"buyCurrency"`
		SellCurrency     string  `json:"sellCurrency"`
		ValidFrom        string  `json:"validFrom"`
		ValidTill        string  `json:"validTill"`
		USDRate          float64 `json:"usdRate"`
		DisplayUSDRate   float64 `json:"displayUsdRate"`
		FavorablePercent float64 `json:"favorablePercent"`
	} `json:"result"`
}

func (c *Client) PlacePendingOrder(ctx context.Context, intent orderintent.PlaceIntent) (tradingflow.MutationResult, error) {
	// The WTS web order API has no time-in-force field: buildPlaceBody always
	// submits a plain limit/market order. Sending CLS/OPG through would
	// silently execute a DAY order, so refuse before any network I/O.
	// Official-API credentials route these via the hybrid broker instead.
	if err := rejectNonDayTimeInForce(intent); err != nil {
		return tradingflow.MutationResult{}, err
	}
	startedAt := time.Now()
	if err := c.ensureTradingMetadata(ctx); err != nil {
		return tradingflow.MutationResult{}, err
	}
	productCode, err := c.resolveProductCode(ctx, intent.Symbol)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	info, err := c.getStockInfo(ctx, productCode)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	price, err := c.getStockPrice(ctx, productCode)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	var meta stockPriceMetadata
	if intent.Market == "kr" {
		meta = stockPriceMetadata{
			Close:        price.Close,
			CloseKRW:     price.Close, // KR stocks are already in KRW
			ExchangeRate: 1,           // no conversion needed
		}
	} else {
		usdRate, err := c.getUSDBaseExchangeRate(ctx)
		if err != nil {
			return tradingflow.MutationResult{}, err
		}
		meta = stockPriceMetadata{
			Close:        price.Close,
			CloseKRW:     math.Round(price.Close * usdRate),
			ExchangeRate: usdRate,
		}
	}
	// Snapshot before submit: reconcile must only consider orders that appear
	// after this mutation, or a repeated identical order matches the old one.
	excludeIDs, snapshotWarn := snapshotOrderIDs(ctx, c, intent.Market)
	bodyPrepare, err := buildPlaceBody(productCode, info.Market.Code, intent, meta, true)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	bodyCreate, err := buildPlaceBody(productCode, info.Market.Code, intent, meta, false)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	autoAcceptFXConsent := false

	var prepare mutationEnvelope[placePrepareResult]
	if err := c.postTradingJSON(ctx, fmt.Sprintf("%s/api/v2/wts/trading/order/prepare", c.certBaseURL), bodyPrepare, &prepare); err != nil {
		return tradingflow.MutationResult{}, classifyPlacePrepareFailure(err)
	}
	if prepare.Result.AuthRequired.Required {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}
	if strings.TrimSpace(prepare.Result.OrderKey) == "" {
		return tradingflow.MutationResult{}, fmt.Errorf("place prepare response did not include order key")
	}
	if intent.Market != "kr" && prepare.Result.PreparedOrderInfo.NeedExchange > 0 {
		if !c.tradingPolicy.DangerousAutomation.AcceptFXConsent {
			return tradingflow.MutationResult{}, c.buildPostPrepareFXBranch(ctx, prepare.Result.PreparedOrderInfo.NeedExchange)
		}
		c.prefetchPostPrepareFXContext(ctx)
		autoAcceptFXConsent = true
	}

	var create mutationEnvelope[cancelResult]
	if err := c.postTradingJSONWithHeaders(ctx, fmt.Sprintf("%s/api/v2/wts/trading/order/create", c.certBaseURL), bodyCreate, map[string]string{
		"X-Order-Key": prepare.Result.OrderKey,
	}, &create); err != nil {
		if submitOutcomeUnknown(err) {
			return tradingflow.MutationResult{}, newOutcomeUnknownError(tradingflow.ActionPlace, err)
		}
		return tradingflow.MutationResult{}, classifyPlaceCreateFailure(err)
	}
	if autoAcceptFXConsent {
		c.acceptPostPrepareFXConsent(ctx)
	}
	if strings.TrimSpace(create.Result.UUID) != "" &&
		strings.TrimSpace(create.Result.Modulus) != "" &&
		strings.TrimSpace(create.Result.Exponent) != "" {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}

	res, err := newOrderReconciler(c).reconcile(ctx, reconciliationRequest{
		kind: "place", productCode: productCode, symbol: info.Symbol, market: intent.Market,
		priceKRW: intent.Price, quantity: intent.Quantity, side: intent.Side, startedAt: startedAt,
		excludeIDs: excludeIDs,
		// US wire values are not ledger-comparable (fractional buys zero
		// quantity/price; KRW/USD inputs cross currencies): symbol, side,
		// and snapshot newness identify the order instead.
		// Only with a snapshot: without exclusion, loose matching could pick a
		// pre-existing order on the same symbol/side and report its id.
		matchLoose: intent.Market == "us" && excludeIDs != nil,
	})
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	if snapshotWarn != "" {
		res.Warnings = append(res.Warnings, snapshotWarn)
	}
	return res, nil
}

// rejectNonDayTimeInForce refuses CLS/OPG before any network I/O. The WTS web
// order API has no time-in-force field — buildPlaceBody always submits a plain
// limit/market order — so letting these through would silently execute a DAY
// order. Official-API credentials route these via the hybrid broker instead.
func rejectNonDayTimeInForce(intent orderintent.PlaceIntent) error {
	if tif := strings.ToUpper(strings.TrimSpace(intent.TimeInForce)); tif != "" && tif != "DAY" {
		return fmt.Errorf("WTS path drops time-in-force %q (plain DAY order would execute): %w — place CLS/OPG through the official API", intent.TimeInForce, tradingflow.ErrPlaceUnsupported)
	}
	// Same shape for the idempotency key: WTS has no such field, so a retry
	// the caller believes is deduplicated would place a second order.
	if intent.ClientOrderID != "" {
		return fmt.Errorf("WTS path has no client order id (a retry would not be deduplicated): %w — use the official API for idempotent orders", tradingflow.ErrPlaceUnsupported)
	}
	return nil
}

func (c *Client) GetOrderAvailableActions(ctx context.Context, orderID string) (map[string]any, error) {
	if err := c.ensureTradingMetadata(ctx); err != nil {
		return nil, err
	}
	if err := c.requireSession(); err != nil {
		return nil, err
	}

	order, err := c.lookupPendingOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("stockCode", order.StockCode)
	query.Set("tradeType", order.TradeType)
	query.Set("orderPriceType", order.OrderPriceTypeCode)
	query.Set("fractional", strconv.FormatBool(order.IsFractionalOrder))
	query.Set("isReservationOrder", strconv.FormatBool(order.IsAfterMarketOrder))

	brokerOrderID := strings.TrimSpace(order.OrderID)
	if brokerOrderID == "" {
		brokerOrderID = orderID
	}

	endpoint := fmt.Sprintf("%s/api/v3/trading/order/%s/available-actions?%s", c.certBaseURL, url.PathEscape(brokerOrderID), query.Encode())

	result := map[string]any{}
	if err := c.getJSON(ctx, endpoint, &result); err != nil {
		var statusErr *StatusError
		if errors.As(err, &statusErr) && (statusErr.StatusCode == 400 || statusErr.StatusCode == 404) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	return result, nil
}

func classifyPlacePrepareFailure(err error) error {
	var statusErr *StatusError
	if !errors.As(err, &statusErr) {
		return err
	}

	message := extractBrokerMessage(statusErr.Body)
	switch classifyPrepareBranch(statusErr.Body) {
	case tradingflow.BranchFundingRequired:
		return &tradingflow.BranchRequiredError{
			Branch:        tradingflow.BranchFundingRequired,
			Source:        tradingflow.BranchSourcePrepareRejection,
			StatusCode:    statusErr.StatusCode,
			BrokerMessage: message,
		}
	case tradingflow.BranchFXConsentRequired:
		return &tradingflow.BranchRequiredError{
			Branch:        tradingflow.BranchFXConsentRequired,
			Source:        tradingflow.BranchSourcePrepareRejection,
			StatusCode:    statusErr.StatusCode,
			BrokerMessage: message,
		}
	default:
		return &tradingflow.PrepareRejectedError{
			StatusCode:    statusErr.StatusCode,
			BrokerMessage: message,
		}
	}
}

// submitOutcomeUnknown reports whether a failed final submit may still have
// been accepted. Only a 3xx/4xx answer proves a rejection; a dropped connection,
// a 5xx, or an unreadable success body does not.
func submitOutcomeUnknown(err error) bool {
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode >= 500
	}
	return !IsAuthError(err)
}

func newOutcomeUnknownError(action tradingflow.Action, err error) error {
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		if messages := collectJSONStringsForKeys(statusErr.Body, map[string]struct{}{"message": {}}); len(messages) > 0 {
			err = fmt.Errorf("%w: %s", err, joinServerMessages(messages))
		}
	}
	return &tradingflow.OutcomeUnknownError{Action: action, Err: err}
}

// classifyPlaceCreateFailure surfaces the broker's rejection reason from an
// order/create error. The prepare step classifies funding/FX branches; a
// create-stage rejection is terminal, so we just want the user to SEE why
// (market closed, price band, etc.) instead of a bare "unexpected status 400".
func classifyPlaceCreateFailure(err error) error {
	var statusErr *StatusError
	if !errors.As(err, &statusErr) {
		return err
	}
	if message := extractBrokerMessage(statusErr.Body); message != "" {
		return fmt.Errorf("주문 생성이 거부되었습니다 (HTTP %d): %s", statusErr.StatusCode, message)
	}
	return err
}

// classifyPrepareBranch reads the raw body, not the masked message, so what is
// hidden from the user cannot change the branch.
func classifyPrepareBranch(body string) tradingflow.Branch {
	texts := uniqueNonEmptyStrings(extractJSONStrings(body))
	if len(texts) == 0 {
		texts = []string{body}
	}
	signals := strings.ToLower(strings.Join(texts, "\n"))

	if containsAny(signals,
		"계좌 잔액이 부족",
		"잔액이 부족",
		"주문가능금액",
		"출금가능금액이 부족",
		"원화 출금가능금액이 부족",
		"환전에 필요한 원화",
		"구매를 위해",
		"채울게요",
		"모바일에서 채우기",
		"insufficient balance",
		"insufficient buying power",
	) {
		return tradingflow.BranchFundingRequired
	}

	hasFXKeyword := containsAny(signals,
		"환전",
		"외화 사용",
		"fx",
		"foreign exchange",
		"conversion",
		"convert",
	)
	hasConsentKeyword := containsAny(signals,
		"동의",
		"승인",
		"확인",
		"consent",
		"approve",
		"agreement",
	)
	if hasFXKeyword && hasConsentKeyword {
		return tradingflow.BranchFXConsentRequired
	}

	return ""
}

func (c *Client) buildPostPrepareFXBranch(ctx context.Context, needExchange float64) error {
	branchErr := &tradingflow.BranchRequiredError{
		Branch:     tradingflow.BranchFXConsentRequired,
		Source:     tradingflow.BranchSourcePostPrepareConfirmation,
		StatusCode: 200,
		FX: &tradingflow.FXConfirmationContext{
			NeedExchangeUSD: needExchange,
		},
	}

	if turnedOn, err := c.getTradingSettingToggle(ctx, "GETTING_BACK_KRW"); err == nil {
		branchErr.FX.GettingBackKRWKnown = true
		branchErr.FX.GettingBackKRW = turnedOn
	}

	if quote, err := c.getExchangeQuoteForBuy(ctx); err == nil {
		branchErr.FX.RateQuoteID = strings.TrimSpace(quote.Result.RateQuoteID)
		branchErr.FX.ValidFrom = strings.TrimSpace(quote.Result.ValidFrom)
		branchErr.FX.ValidTill = strings.TrimSpace(quote.Result.ValidTill)

		rate := quote.Result.USDRate
		if rate <= 0 {
			rate = quote.Result.DisplayUSDRate
		}
		if rate > 0 {
			branchErr.FX.USDExchangeRate = rate
			branchErr.FX.EstimatedExchangeKRW = math.Round(needExchange * rate)
		}
	}

	return branchErr
}

func (c *Client) acceptPostPrepareFXConsent(ctx context.Context) {
	_ = c.setTradingSettingToggle(ctx, "EXCHANGE_INFO_CHECK", true)
}

func (c *Client) prefetchPostPrepareFXContext(ctx context.Context) {
	_, _ = c.getTradingSettingToggle(ctx, "GETTING_BACK_KRW")
	_, _ = c.getExchangeQuoteForBuy(ctx)
}

// extractBrokerMessage returns the sentences the broker wrote for the user, safe
// to print. Other fields may hold account data, so without a known field only
// the error code is left.
func extractBrokerMessage(body string) string {
	preferred := collectJSONStringsForKeys(body, map[string]struct{}{
		"title":       {},
		"message":     {},
		"body":        {},
		"description": {},
		"error":       {},
		"detail":      {},
	})
	if len(preferred) > 0 {
		return joinServerMessages(preferred)
	}
	return privacy.ServerError(body)
}

func joinServerMessages(messages []string) string {
	safe := make([]string, len(messages))
	for i, message := range messages {
		safe[i] = privacy.ServerMessage(message)
	}
	return strings.Join(uniqueNonEmptyStrings(safe), " / ")
}

func collectJSONStringsForKeys(body string, keys map[string]struct{}) []string {
	var payload any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil
	}
	values := []string{}
	var visit func(any)
	visit = func(node any) {
		switch typed := node.(type) {
		case map[string]any:
			for key, value := range typed {
				if _, ok := keys[strings.ToLower(strings.TrimSpace(key))]; ok {
					if text, ok := value.(string); ok {
						values = append(values, text)
					}
				}
				visit(value)
			}
		case []any:
			for _, value := range typed {
				visit(value)
			}
		}
	}
	visit(payload)
	return values
}

func extractJSONStrings(body string) []string {
	var payload any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil
	}
	values := []string{}
	var visit func(any)
	visit = func(node any) {
		switch typed := node.(type) {
		case map[string]any:
			for _, value := range typed {
				visit(value)
			}
		case []any:
			for _, value := range typed {
				visit(value)
			}
		case string:
			values = append(values, typed)
		}
	}
	visit(payload)
	return values
}

func uniqueNonEmptyStrings(values []string) []string {
	seen := map[string]struct{}{}
	unique := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}

func containsAny(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if needle == "" {
			continue
		}
		if strings.Contains(haystack, strings.ToLower(needle)) {
			return true
		}
	}
	return false
}

// verifyCancelSymbol checks the user-asserted symbol against the looked-up
// order before mutating it. The intent symbol is required, so a mismatch is a
// hard refusal; a resolution failure is too (fail-closed — a typo'd symbol
// must not cancel an unchecked order).
func (c *Client) verifyCancelSymbol(ctx context.Context, intent orderintent.CancelIntent, order pendingOrderDetails) error {
	code, err := c.resolveProductCode(ctx, intent.Symbol)
	if err != nil {
		return fmt.Errorf("refusing to cancel order %q: cannot resolve symbol %q (%v)", intent.OrderID, intent.Symbol, err)
	}
	if code != order.StockCode {
		return fmt.Errorf("refusing to cancel order %q: it belongs to product %q, not symbol %q", intent.OrderID, order.StockCode, intent.Symbol)
	}
	return nil
}

func (c *Client) CancelPendingOrder(ctx context.Context, intent orderintent.CancelIntent) (tradingflow.MutationResult, error) {
	startedAt := time.Now()
	if err := c.ensureTradingMetadata(ctx); err != nil {
		return tradingflow.MutationResult{}, err
	}
	order, err := c.lookupPendingOrder(ctx, intent.OrderID)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	if err := c.verifyCancelSymbol(ctx, intent, order); err != nil {
		return tradingflow.MutationResult{}, err
	}

	excludeIDs, snapshotWarn := snapshotOrderIDs(ctx, c, orderintent.InferMarketFromStockCode(order.StockCode))
	bodyPrepare, bodyCancel, err := buildCancelBodies(order)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	var prepare mutationEnvelope[cancelPrepareResult]
	if err := c.postTradingJSON(ctx, fmt.Sprintf("%s/api/v2/wts/trading/order/cancel/prepare/%s/%s", c.certBaseURL, order.OrderedDate, order.OrderNo), bodyPrepare, &prepare); err != nil {
		return tradingflow.MutationResult{}, err
	}
	if prepare.Result.AuthRequired.Required {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}
	if strings.TrimSpace(prepare.Result.OrderKey) == "" {
		return tradingflow.MutationResult{}, fmt.Errorf("cancel prepare response did not include order key")
	}

	var cancel mutationEnvelope[cancelResult]
	if err := c.postTradingJSONWithHeaders(ctx, fmt.Sprintf("%s/api/v3/wts/trading/order/cancel/%s/%s", c.certBaseURL, order.OrderedDate, order.OrderNo), bodyCancel, map[string]string{
		"X-Order-Key": prepare.Result.OrderKey,
	}, &cancel); err != nil {
		if submitOutcomeUnknown(err) {
			err = newOutcomeUnknownError(tradingflow.ActionCancel, err)
		}
		return tradingflow.MutationResult{}, err
	}
	if strings.TrimSpace(cancel.Result.UUID) != "" &&
		strings.TrimSpace(cancel.Result.Modulus) != "" &&
		strings.TrimSpace(cancel.Result.Exponent) != "" {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}
	if strings.TrimSpace(cancel.Result.Message) == "" {
		return tradingflow.MutationResult{}, fmt.Errorf("cancel response did not include confirmation message")
	}

	expectedQty := order.PendingQuantity
	if expectedQty == 0 {
		expectedQty = order.Quantity
	}

	res, err := newOrderReconciler(c).reconcile(ctx, reconciliationRequest{
		kind: "cancel", originalOrderID: intent.OrderID, productCode: order.StockCode,
		originalRef: referenceOrderIdentifier(order.OrderedDate, order.OrderNo, order.OrderID),
		symbol:      intent.Symbol, market: orderintent.InferMarketFromStockCode(order.StockCode),
		priceKRW: order.OrderPrice, quantity: expectedQty, side: order.TradeType, startedAt: startedAt,
		excludeIDs: excludeIDs,
	})
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	if snapshotWarn != "" {
		res.Warnings = append(res.Warnings, snapshotWarn)
	}
	return res, nil
}

func (c *Client) AmendPendingOrder(ctx context.Context, intent orderintent.AmendIntent) (tradingflow.MutationResult, error) {
	startedAt := time.Now()
	if err := c.ensureTradingMetadata(ctx); err != nil {
		return tradingflow.MutationResult{}, err
	}
	order, err := c.lookupPendingOrder(ctx, intent.OrderID)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	info, err := c.getStockInfo(ctx, order.StockCode)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	market := orderintent.InferMarketFromStockCode(order.StockCode)
	orderCurrency := "USD"
	if market == "kr" {
		orderCurrency = "KRW"
	}
	// The code pattern alone decides how the price is sent, and its fallback is
	// "us". Refuse when the listing itself does not agree.
	if info.Currency != orderCurrency && !(market == "kr" && info.Currency == "") {
		return tradingflow.MutationResult{}, fmt.Errorf("refusing to amend order %q: %s looks like a %s stock but is listed in %q", intent.OrderID, order.StockCode, orderCurrency, info.Currency)
	}
	if err := intent.CheckOrderCurrency(orderCurrency); err != nil {
		return tradingflow.MutationResult{}, err
	}

	// KR amends are KRW-denominated and USD prices are sent as given: no dollar
	// rate is fetched (or billed as a failure mode) for them.
	var rate float64
	if market != "kr" && intent.CurrencyMode != "USD" {
		rate, err = c.getUSDBaseExchangeRate(ctx)
		if err != nil {
			return tradingflow.MutationResult{}, err
		}
	}

	excludeIDs, snapshotWarn := snapshotOrderIDs(ctx, c, market)
	bodyPrepare, expectedPrice, expectedQty, err := buildAmendBody(order, info.Market.Code, rate, intent, true)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	bodyCorrect, _, _, err := buildAmendBody(order, info.Market.Code, rate, intent, false)
	if err != nil {
		return tradingflow.MutationResult{}, err
	}

	var prepare mutationEnvelope[cancelPrepareResult]
	if err := c.postTradingJSON(ctx, fmt.Sprintf("%s/api/v2/wts/trading/order/correct/prepare/%s/%s", c.certBaseURL, order.OrderedDate, order.OrderNo), bodyPrepare, &prepare); err != nil {
		return tradingflow.MutationResult{}, err
	}
	if prepare.Result.AuthRequired.Required {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}

	var correct mutationEnvelope[cancelResult]
	if err := c.postTradingJSON(ctx, fmt.Sprintf("%s/api/v2/wts/trading/order/correct/%s/%s", c.certBaseURL, order.OrderedDate, order.OrderNo), bodyCorrect, &correct); err != nil {
		if submitOutcomeUnknown(err) {
			err = newOutcomeUnknownError(tradingflow.ActionAmend, err)
		}
		return tradingflow.MutationResult{}, err
	}
	if strings.TrimSpace(correct.Result.UUID) != "" &&
		strings.TrimSpace(correct.Result.Modulus) != "" &&
		strings.TrimSpace(correct.Result.Exponent) != "" {
		return tradingflow.MutationResult{}, tradingflow.ErrInteractiveAuthRequired
	}

	res, err := newOrderReconciler(c).reconcile(ctx, reconciliationRequest{
		kind: "amend", originalOrderID: intent.OrderID, productCode: order.StockCode,
		symbol: info.Symbol, market: market,
		priceKRW: expectedPrice, quantity: expectedQty, side: order.TradeType, startedAt: startedAt,
		excludeIDs: excludeIDs,
		// The ledger shows KRW, so a USD price cannot be compared with it. As
		// with place, relax only when a snapshot excludes old orders.
		matchAnyPrice: intent.Price != nil && intent.CurrencyMode == "USD" && excludeIDs != nil,
	})
	if err != nil {
		return tradingflow.MutationResult{}, err
	}
	if snapshotWarn != "" {
		res.Warnings = append(res.Warnings, snapshotWarn)
	}
	return res, nil
}

func (c *Client) HasPendingOrder(ctx context.Context, orderID string) (bool, error) {
	orders, err := c.ListPendingOrders(ctx)
	if err != nil {
		return false, err
	}

	for _, order := range orders {
		if orderMatchesID(order.Raw, orderID) {
			return true, nil
		}
	}

	return false, nil
}

func (c *Client) getUSDBaseExchangeRate(ctx context.Context) (float64, error) {
	var envelope struct {
		Result struct {
			Rate float64 `json:"rate"`
		} `json:"result"`
	}
	if err := c.getJSON(ctx, c.apiBaseURL+"/api/v1/exchange/usd/base-exchange-rate", &envelope); err != nil {
		return 0, err
	}
	if envelope.Result.Rate <= 0 {
		return 0, fmt.Errorf("usd base exchange rate was empty")
	}
	return envelope.Result.Rate, nil
}

func (c *Client) getTradingSettingToggle(ctx context.Context, category string) (bool, error) {
	var envelope tradingSettingToggleEnvelope
	endpoint := fmt.Sprintf("%s/api/v1/trading/settings/toggle/find?categoryName=%s", c.apiBaseURL, url.QueryEscape(category))
	if err := c.getJSON(ctx, endpoint, &envelope); err != nil {
		return false, err
	}
	return envelope.Result.TurnedOn, nil
}

func (c *Client) setTradingSettingToggle(ctx context.Context, category string, turnedOn bool) error {
	body, err := json.Marshal(map[string]any{
		"categoryName": category,
		"turnedOn":     turnedOn,
	})
	if err != nil {
		return err
	}
	return c.postEmptyJSONWithBody(ctx, c.apiBaseURL+"/api/v1/trading/settings/toggle", body)
}

func (c *Client) getExchangeQuoteForBuy(ctx context.Context) (exchangeQuoteForBuyEnvelope, error) {
	var envelope exchangeQuoteForBuyEnvelope
	if err := c.getJSON(ctx, c.apiBaseURL+"/api/v1/exchange/current-quote/for-buy", &envelope); err != nil {
		return exchangeQuoteForBuyEnvelope{}, err
	}
	return envelope, nil
}

func (c *Client) postEmptyJSON(ctx context.Context, endpoint string) error {
	return c.postRawJSON(ctx, endpoint, []byte("{}"))
}

func (c *Client) postEmptyJSONWithBody(ctx context.Context, endpoint string, body []byte) error {
	return c.postRawJSON(ctx, endpoint, body)
}

func (c *Client) postRawJSON(ctx context.Context, endpoint string, body []byte) error {
	_, err := c.postJSONBytes(ctx, endpoint, body, nil)
	return err
}

func (c *Client) postTradingJSON(ctx context.Context, endpoint string, body []byte, target any) error {
	return c.postTradingJSONWithHeaders(ctx, endpoint, body, nil, target)
}

func (c *Client) postTradingJSONWithHeaders(ctx context.Context, endpoint string, body []byte, extraHeaders map[string]string, target any) error {
	data, err := c.postJSONBytes(ctx, endpoint, body, extraHeaders)
	if err != nil {
		return err
	}
	if target == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, target)
}

func (c *Client) postJSONBytes(ctx context.Context, endpoint string, body []byte, extraHeaders map[string]string) ([]byte, error) {
	if len(body) == 0 {
		body = []byte("{}")
	}
	req, err := httpNewRequestWithBody(ctx, endpoint, body)
	if err != nil {
		return nil, err
	}
	c.applySession(req)
	c.applyTradingHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	for name, value := range extraHeaders {
		req.Header.Set(name, value)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := readBodyCapped(resp.Body, maxJSONBodyBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newStatusError(resp.StatusCode, endpoint, data)
	}
	return data, nil
}

func (c *Client) lookupPendingOrder(ctx context.Context, orderID string) (pendingOrderDetails, error) {
	orders, err := c.ListPendingOrders(ctx)
	if err != nil {
		return pendingOrderDetails{}, err
	}

	var matched []pendingOrderDetails
	var labels []string
	for _, order := range orders {
		if order.ID != orderID && !orderMatchesID(order.Raw, orderID) {
			continue
		}
		decoded, err := decodePendingOrderDetails(order.Raw)
		if err != nil {
			return pendingOrderDetails{}, err
		}
		matched = append(matched, decoded)
		labels = append(labels, strconv.Quote(pendingOrderLabel(decoded)))
	}
	if len(matched) == 0 {
		return pendingOrderDetails{}, fmt.Errorf("pending order %s was not found", orderID)
	}
	// A bare order number can repeat across dates: cancelling the first match
	// could hit another day's order, so refuse instead of guessing.
	if len(matched) > 1 {
		return pendingOrderDetails{}, fmt.Errorf("ambiguous order id %q matches %d pending orders (%s) — use the full date/order identifier", orderID, len(matched), strings.Join(labels, ", "))
	}
	return matched[0], nil
}

// pendingOrderLabel renders a match for ambiguity errors: the date/orderNo
// composite the user must pass to disambiguate, when present.
func pendingOrderLabel(order pendingOrderDetails) string {
	if strings.TrimSpace(order.OrderedDate) != "" && strings.TrimSpace(order.OrderNo) != "" {
		return order.OrderedDate + "/" + order.OrderNo
	}
	if strings.TrimSpace(order.OrderID) != "" {
		return order.OrderID
	}
	return order.StockCode
}

func orderMatchesID(raw json.RawMessage, orderID string) bool {
	var envelope struct {
		OrderNo       any    `json:"orderNo"`
		OrderID       string `json:"orderId"`
		ID            string `json:"id"`
		OrderedDate   string `json:"orderedDate"`
		UserOrderDate string `json:"userOrderDate"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return false
	}

	if envelope.OrderID == orderID || envelope.ID == orderID {
		return true
	}
	if referenceOrderIdentifier(envelope.OrderedDate, envelope.OrderNo, envelope.OrderID) == orderID {
		return true
	}
	if referenceOrderIdentifier(envelope.UserOrderDate, envelope.OrderNo, envelope.OrderID) == orderID {
		return true
	}

	switch value := envelope.OrderNo.(type) {
	case string:
		return strings.TrimSpace(value) == orderID
	case float64:
		return strconv.FormatInt(int64(value), 10) == orderID
	}

	return false
}

func decodePendingOrderDetails(raw json.RawMessage) (pendingOrderDetails, error) {
	var payload struct {
		OrderID            string  `json:"orderId"`
		OrderNo            any     `json:"orderNo"`
		OrderedDate        string  `json:"orderedDate"`
		StockCode          string  `json:"stockCode"`
		TradeType          string  `json:"tradeType"`
		OrderPrice         float64 `json:"orderPrice"`
		OrderUSDPrice      float64 `json:"orderUsdPrice"`
		Quantity           float64 `json:"quantity"`
		PendingQuantity    float64 `json:"pendingQuantity"`
		OrderPriceTypeCode string  `json:"orderPriceTypeCode"`
		IsFractionalOrder  bool    `json:"isFractionalOrder"`
		IsAfterMarketOrder bool    `json:"isAfterMarketOrder"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return pendingOrderDetails{}, err
	}

	return pendingOrderDetails{
		OrderID:            payload.OrderID,
		OrderNo:            normalizeOrderIdentifier(payload.OrderNo, ""),
		OrderedDate:        payload.OrderedDate,
		StockCode:          payload.StockCode,
		TradeType:          payload.TradeType,
		OrderPrice:         payload.OrderPrice,
		OrderUSDPrice:      payload.OrderUSDPrice,
		Quantity:           payload.Quantity,
		PendingQuantity:    payload.PendingQuantity,
		OrderPriceTypeCode: payload.OrderPriceTypeCode,
		IsFractionalOrder:  payload.IsFractionalOrder,
		IsAfterMarketOrder: payload.IsAfterMarketOrder,
	}, nil
}

func buildAmendBody(order pendingOrderDetails, marketCode string, usdRate float64, intent orderintent.AmendIntent, withOrderKey bool) ([]byte, float64, float64, error) {
	// Amend applies to the surviving quantity: default to what is still
	// pending (the cancel path uses PendingQuantity for the same reason).
	// Falling back to the total only when pending is unset keeps a data
	// quirk from producing a zero-quantity amend.
	targetQty := order.PendingQuantity
	if targetQty <= 0 {
		targetQty = order.Quantity
	}
	if intent.Quantity != nil {
		targetQty = *intent.Quantity
	}

	targetPrice := order.OrderPrice
	if intent.Price != nil {
		targetPrice = *intent.Price
	}
	// KR orders are KRW-denominated on the wire (same as buildPlaceBody): no
	// FX conversion. US orders send USD: a new USD price goes as given, a new
	// KRW price divides by the current rate; a priceless (quantity-only) amend
	// keeps the order's own USD price instead of re-deriving it from KRW at
	// today's rate.
	var priceValue float64
	switch {
	case orderintent.InferMarketFromStockCode(order.StockCode) == "kr":
		priceValue = targetPrice
	case intent.Price == nil:
		priceValue = order.OrderUSDPrice
	case intent.CurrencyMode == "USD":
		priceValue = roundUSDPrice(targetPrice)
	default:
		priceValue = roundUSDPrice(targetPrice / usdRate)
	}

	payload := map[string]any{
		"stockCode":              order.StockCode,
		"market":                 marketCode,
		"currencyMode":           "KRW",
		"tradeType":              order.TradeType,
		"price":                  priceValue,
		"quantity":               targetQty,
		"orderAmount":            0,
		"orderPriceType":         order.OrderPriceTypeCode,
		"agreedOver100Million":   false,
		"max":                    false,
		"isReservationOrder":     order.IsAfterMarketOrder,
		"openPriceSinglePriceYn": false,
	}
	if withOrderKey {
		payload["withOrderKey"] = true
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, 0, err
	}
	return body, targetPrice, targetQty, nil
}

func buildCancelBodies(order pendingOrderDetails) ([]byte, []byte, error) {
	base := map[string]any{
		"isAfterMarketOrder": order.IsAfterMarketOrder,
		"quantity":           order.PendingQuantity,
		"stockCode":          order.StockCode,
		"tradeType":          order.TradeType,
		"isReservationOrder": order.IsAfterMarketOrder,
	}

	preparePayload := make(map[string]any, len(base)+1)
	for key, value := range base {
		preparePayload[key] = value
	}
	preparePayload["withOrderKey"] = true

	bodyPrepare, err := json.Marshal(preparePayload)
	if err != nil {
		return nil, nil, err
	}
	bodyCancel, err := json.Marshal(base)
	if err != nil {
		return nil, nil, err
	}
	return bodyPrepare, bodyCancel, nil
}

func buildPlaceBody(productCode, marketCode string, intent orderintent.PlaceIntent, meta stockPriceMetadata, withOrderKey bool) ([]byte, error) {
	var priceValue float64
	var quantityValue float64
	var orderAmount float64
	orderPriceType := "00" // limit

	switch {
	case intent.Fractional:
		// Fractional US market order. BUY is amount-based (`orderAmount`); SELL
		// is quantity-based (a decimal share count) — matching the official
		// Open API (≥1.1.5: decimal `quantity` for US MARKET SELL).
		priceValue = 0
		orderPriceType = "01" // market
		if intent.Side == "sell" {
			// Decimal share count goes through the `quantity` field as-is;
			// json.Marshal serializes e.g. 0.5 → 0.5.
			quantityValue = intent.Quantity
			orderAmount = 0
		} else {
			// Wire payload always carries currencyMode="KRW" (matches Toss web
			// spec and the rest of buildPlaceBody), so a USD amount must be
			// converted to KRW before it lands in the orderAmount field. Without
			// this, server reads `orderAmount: 100` as ₩100 and rejects with
			// "금액주문은 $1 또는 1,000원 이상" — see issue #28.
			quantityValue = 0
			if intent.CurrencyMode == "USD" {
				orderAmount = math.Round(intent.Amount * meta.ExchangeRate)
			} else {
				orderAmount = math.Round(intent.Amount)
			}
		}
	case intent.Market == "kr":
		priceValue = intent.Price
		quantityValue = intent.Quantity
	case intent.Market == "us" && intent.CurrencyMode == "USD":
		// US limit + USD input: price field carries USD rounded to tick
		// precision (4dp below $1, 2dp at or above).
		priceValue = roundUSDPrice(intent.Price)
		quantityValue = intent.Quantity
	default:
		// US limit + KRW input: convert to USD using server-provided rate.
		priceValue = roundUSDPrice(intent.Price / meta.ExchangeRate)
		quantityValue = intent.Quantity
	}

	// Toss wire payload always uses currencyMode="KRW" even for US orders;
	// the price field carries USD in that case. Matches every captured
	// order/prepare body in docs/trading/rpc-catalog.md.
	payload := map[string]any{
		"stockCode":              productCode,
		"market":                 marketCode,
		"currencyMode":           "KRW",
		"tradeType":              intent.Side,
		"price":                  priceValue,
		"quantity":               quantityValue,
		"orderAmount":            orderAmount,
		"orderPriceType":         orderPriceType,
		"agreedOver100Million":   false,
		"marginTrading":          false,
		"max":                    false,
		"isReservationOrder":     false,
		"openPriceSinglePriceYn": false,
	}

	if intent.Fractional {
		payload["isFractionalOrder"] = true
	}

	// US stocks need allowAutoExchange for KRW→USD conversion
	if intent.Market != "kr" {
		payload["allowAutoExchange"] = true
	}

	if withOrderKey {
		payload["withOrderKey"] = true
	} else {
		extra := map[string]any{
			"close":       meta.Close,
			"orderMethod": "종목상세__주문하기",
		}
		if intent.Market != "kr" {
			extra["closeKrw"] = meta.CloseKRW
			extra["exchangeRate"] = meta.ExchangeRate
		}
		payload["extra"] = extra
	}

	return json.Marshal(payload)
}

// roundUSDPrice rounds a USD wire price to the venue tick precision: 4 decimals
// below $1, 2 decimals at or above (nearest, half away from zero). The old
// round2 truncated sub-$1 quotes to cents — e.g. a captured 700/1472.8 order
// went out as 0.48 instead of the browser's 0.4753 (issue #4).
func roundUSDPrice(value float64) float64 {
	if value < 1 {
		return math.Round(value*10000) / 10000
	}
	return math.Round(value*100) / 100
}

func equalFloat(a, b float64) bool {
	return math.Abs(a-b) < 0.000001
}
