package official

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/coder/websocket"
)

// 실시간 웹소켓 (AsyncAPI 3.0, 2026-08-19 출시). 스펙은
// docs/migration/asyncapi.latest.json, 분석은
// docs/reverse-engineering/change-analysis/2026-08-19.md.
const (
	defaultStreamURL = "wss://openapi-ws.tossinvest.com/ws/v1"

	// 서버는 **클라이언트로부터의 수신**이 180초 없으면 끊는다. 서버가 보내주는
	// 데이터는 이 타이머를 리셋하지 않으므로, 체결이 쏟아지는 중에도 PING 을 보내야
	// 한다. 스펙 권장 간격이 60초다.
	streamPingInterval = 60 * time.Second

	// 스펙이 지정한 재연결 백오프 (1s → 2s → 4s …, REST 429 대응과 동일).
	streamInitialBackoff = 1 * time.Second
	streamMaxBackoff     = 60 * time.Second

	// 이 시간 이상 유지된 연결 뒤의 절단은 일시 장애로 보고 백오프를 리셋한다.
	// 짧게 깨지는 반복 장애만 백오프를 키운다.
	streamHealthyThreshold = time.Minute
)

// ErrStreamShutdown 은 서버 배포 직전에 오는 server-shutdown 프레임이다. 장애가
// 아니라 예고된 핸드오프라 백오프를 키우지 않고 곧바로 재연결한다.
var ErrStreamShutdown = errors.New("official: server requested reconnect")

// ErrStreamUnauthorized marks a websocket handshake the server refused for
// credentials reasons (401 even after a token refresh, or 403). Refreshing or
// retrying cannot fix it — the key is revoked, rotated, or the IP is not
// allowed — so StreamWithRetry returns it instead of looping forever.
var ErrStreamUnauthorized = errors.New("official: websocket handshake unauthorized")

// ErrStreamAuthRevoked marks a server-sent auth-revoked frame: the token was
// re-validated mid-connection and rejected. Reconnecting with a fresh token
// usually fixes it; revocation right after such a reconnect does not.
var ErrStreamAuthRevoked = errors.New("official: stream token revoked (auth-revoked)")

// Subscription 은 구독 선언 배열의 항목 하나다. Type 은 "trade:us" · "orderbook:kr" ·
// "personal:order" · "personal:conditional-order", Codes 는 심볼 목록(personal
// 채널은 accountSeq 를 문자열로).
type Subscription struct {
	Type  string   `json:"type"`
	Codes []string `json:"codes"`
}

// StreamFrame 은 수신 프레임이다. 한 연결에 ack·데이터·에러·pong 이 섞여 오고
// top-level Type 으로만 갈린다.
type StreamFrame struct {
	Type       string          `json:"type"` // subscriptions | message | error | pong
	Topic      string          `json:"topic,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Subscribed []string        `json:"subscribed,omitempty"`
	Rejected   []StreamReject  `json:"rejected,omitempty"`
	Error      *StreamError    `json:"error,omitempty"`
}

type StreamReject struct {
	Target  string `json:"target"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type StreamError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WithStreamURL overrides the websocket endpoint (used in tests).
func WithStreamURL(u string) Option {
	return func(c *Client) { c.streamURL = u }
}

// Stream opens one websocket connection, declares subs, and calls handler for
// every frame until the context is cancelled or the connection drops.
//
// 구독은 **선언형 full-replace** 다 — 배열 하나가 곧 현재 구독 전체이고,
// subscribe/unsubscribe 액션은 없다. 그래서 여러 채널을 한 연결에 담는다.
func (c *Client) Stream(ctx context.Context, subs []Subscription, handler func(StreamFrame)) error {
	if len(subs) == 0 {
		return errors.New("official: no subscriptions declared")
	}
	tok, err := c.tm.token(ctx)
	if err != nil {
		// 교체·폐기된 키는 토큰 교환 단계에서 이미 ErrAuth/ErrIPNotAllowed 로 온다.
		if isPermanentAuth(err) {
			return fmt.Errorf("%w: %w", ErrStreamUnauthorized, err)
		}
		return err
	}

	dial := func(tok string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, c.streamURLOrDefault(), &websocket.DialOptions{
			HTTPClient: c.hc,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}},
		})
	}
	conn, resp, err := dial(tok)
	if err != nil && resp != nil && resp.StatusCode == http.StatusUnauthorized {
		// 캐시 토큰이 폐기·교체됐을 수 있다: refresh 후 한 번만 다시 다이얼한다.
		// 그래도 401이면 자격증명 자체가 문제라 영원히 재시도해 봐야 소용없다.
		refreshed, rerr := c.tm.refresh(ctx, tok)
		if rerr != nil {
			// refresh 자체의 429·5xx·네트워크 장애는 일시적이다: 재시도 가능한
			// 오류로 돌려주고, 자격증명 거부일 때만 영구 실패로 본다.
			if isPermanentAuth(rerr) {
				return fmt.Errorf("%w: token refresh: %w", ErrStreamUnauthorized, rerr)
			}
			return fmt.Errorf("official: websocket token refresh: %w", rerr)
		}
		tok = refreshed
		conn, resp, err = dial(tok)
	}
	if err != nil {
		// 인증·허용 IP 실패는 handshake 의 HTTP 상태로만 온다 (101 이 아니면 본문 없음).
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return fmt.Errorf("official: websocket handshake HTTP %d (permanent, not retrying): %w", resp.StatusCode, ErrStreamUnauthorized)
		}
		if resp != nil {
			return fmt.Errorf("official: websocket handshake HTTP %d: %w", resp.StatusCode, err)
		}
		return fmt.Errorf("official: websocket dial: %w", err)
	}
	// 시세는 프레임이 작지만 주문 스냅샷은 크다. 기본 32KiB 로는 잘린다.
	conn.SetReadLimit(1 << 20)
	defer conn.CloseNow()

	decl, err := json.Marshal(subs)
	if err != nil {
		return fmt.Errorf("official: encode subscriptions: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, decl); err != nil {
		return fmt.Errorf("official: declare subscriptions: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go pingLoop(ctx, conn)

	for {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("official: read: %w", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var frame StreamFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			continue // 순수 텍스트 keepalive 응답 등 JSON 이 아닌 프레임
		}
		handler(frame)
		if frame.Type == "error" && frame.Error != nil && frame.Error.Code == "server-shutdown" {
			return ErrStreamShutdown
		}
		if frame.Type == "error" && frame.Error != nil && frame.Error.Code == "auth-revoked" {
			// AsyncAPI 1.2.3: the server re-validates the token mid-connection
			// and closes on expiry, reissue/revocation, an IP removed from the
			// allowlist, or an unsupported account. Swap the token now so the
			// reconnect does not first try the revoked one.
			if _, rerr := c.tm.refresh(ctx, tok); rerr != nil && isPermanentAuth(rerr) {
				return fmt.Errorf("%w: token refresh after auth-revoked: %w", ErrStreamUnauthorized, rerr)
			}
			return ErrStreamAuthRevoked
		}
	}
}

// pingLoop sends the plain-text uppercase PING keepalive. JSON 이 아니다.
func pingLoop(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(streamPingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := conn.Write(ctx, websocket.MessageText, []byte("PING")); err != nil {
				return
			}
		}
	}
}

// StreamWithRetry reconnects with exponential backoff and re-declares subs.
//
// 무손실 보장은 연결 세션 내부에 한정된다 — 끊긴 구간의 주문 이벤트는 재전송되지
// 않으므로, 호출자는 재연결 후 `GET /api/v1/orders` 로 재동기화해야 한다.
func (c *Client) StreamWithRetry(ctx context.Context, subs []Subscription, handler func(StreamFrame), logf func(string, ...any)) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	backoff := streamInitialBackoff
	revokedBefore := false
	for {
		started := time.Now()
		err := c.Stream(ctx, subs, handler)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 자격증명·허용 IP 거부는 재시도로 고쳐지지 않는다: 영원히
		// 재연결하는 대신 호출자에게 반환한다 (logf 에만 남기고 묻지 않는다).
		if errors.Is(err, ErrStreamUnauthorized) {
			return err
		}
		if errors.Is(err, ErrStreamAuthRevoked) {
			// Revoked again soon after reconnecting with a fresh token: the
			// cause is not the token (IP allowlist, unsupported account), so
			// reconnecting forever cannot fix it.
			if revokedBefore && !streamResetBackoff(time.Since(started)) {
				return fmt.Errorf("%w: revoked again right after reconnecting with a fresh token (check the allowed IPs and the subscribed account)", ErrStreamUnauthorized)
			}
			revokedBefore = true
			logf("stream: server revoked the token (auth-revoked); reconnecting with a fresh token")
			backoff = streamInitialBackoff
			continue
		}
		revokedBefore = false
		if errors.Is(err, ErrStreamShutdown) {
			// 예고된 배포 핸드오프 — 백오프를 키우지 않는다.
			logf("stream: server requested reconnect")
			backoff = streamInitialBackoff
		} else if streamResetBackoff(time.Since(started)) {
			// 오래 유지된 연결 뒤의 절단은 일시 장애다: 최대값에서
			// 이어가지 않고 처음부터 다시 기다린다.
			logf("stream: disconnected after %s, resetting backoff: %v", time.Since(started).Round(time.Second), err)
			backoff = streamInitialBackoff
		} else {
			logf("stream: disconnected, reconnecting in %s: %v", backoff, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		// 지금 값으로 기다린 뒤에 키운다: 1s → 2s → 4s … (로그와 실제 대기가 일치).
		if backoff < streamMaxBackoff {
			backoff *= 2
		}
	}
}

// isPermanentAuth reports a credentials rejection that retrying cannot fix.
func isPermanentAuth(err error) bool {
	return errors.Is(err, ErrAuth) || errors.Is(err, ErrIPNotAllowed)
}

// streamResetBackoff reports whether a disconnect after the given uptime is a
// transient blip (reset to the initial backoff) rather than a flapping loop
// (keep growing). Healthy connections reset; short-lived ones keep backing off.
func streamResetBackoff(uptime time.Duration) bool {
	return uptime >= streamHealthyThreshold
}

func (c *Client) streamURLOrDefault() string {
	if c.streamURL != "" {
		return c.streamURL
	}
	return defaultStreamURL
}

// StreamSubscriptions builds the declaration array from per-channel symbol
// lists. Numeric-leading six-character alphanumeric codes are inferred as KR;
// other symbols are treated as US tickers. Server subscription support may vary.
//
// orderAccounts and conditionalOrderAccounts are accountSeq values for the
// own-order and own-conditional-order channels; empty leaves the channel out.
func StreamSubscriptions(trade, orderbook, orderAccounts, conditionalOrderAccounts []string) []Subscription {
	var subs []Subscription
	for _, ch := range []struct {
		prefix  string
		symbols []string
	}{{"trade", trade}, {"orderbook", orderbook}} {
		byMarket := map[string][]string{}
		for _, s := range ch.symbols {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			byMarket[marketOf(s)] = append(byMarket[marketOf(s)], strings.ToUpper(s))
		}
		for _, m := range []string{"kr", "us"} {
			if codes := byMarket[m]; len(codes) > 0 {
				subs = append(subs, Subscription{Type: ch.prefix + ":" + m, Codes: codes})
			}
		}
	}
	if len(orderAccounts) > 0 {
		subs = append(subs, Subscription{Type: "personal:order", Codes: orderAccounts})
	}
	if len(conditionalOrderAccounts) > 0 {
		subs = append(subs, Subscription{Type: conditionalOrderChannel, Codes: conditionalOrderAccounts})
	}
	return subs
}

const conditionalOrderChannel = "personal:conditional-order"

// ConditionalOrderEvent is one own-conditional-order status change. Event and
// the order's statuses are passed through as sent: the spec requires clients
// to accept unknown codes.
type ConditionalOrderEvent struct {
	Event      string
	AccountSeq string
	Order      domain.ConditionalOrder
}

// ConditionalOrderEvent decodes a conditional-order message. ok is false for
// every other frame and for a payload that does not name an order.
func (f StreamFrame) ConditionalOrderEvent() (event ConditionalOrderEvent, ok bool) {
	if f.Type != "message" || !IsConditionalOrderTopic(f.Topic) {
		return event, false
	}
	var raw struct {
		Event            string              `json:"event"`
		AccountSeq       string              `json:"accountSeq"`
		ConditionalOrder apiConditionalOrder `json:"conditionalOrder"`
	}
	if err := json.Unmarshal(f.Data, &raw); err != nil || raw.ConditionalOrder.ConditionalOrderID == "" {
		return event, false
	}
	return ConditionalOrderEvent{Event: raw.Event, AccountSeq: raw.AccountSeq, Order: adaptConditionalOrder(raw.ConditionalOrder)}, true
}

// IsConditionalOrderTopic reports whether a message topic or a rejected target
// belongs to the own-conditional-order channel.
func IsConditionalOrderTopic(topic string) bool {
	return strings.HasPrefix(topic, conditionalOrderChannel+":")
}

// marketOf expects the bare symbols the official API uses (no "A" prefix).
func marketOf(symbol string) string {
	if orderintent.IsKRStockCode(symbol) {
		return "kr"
	}
	return "us"
}
