package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	tradingflow "github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// mutationServer 는 대기 주문 하나가 있는 국내 종목 서버다. 주문 요청에는
// submit 이 응답하고, 접수 이후의 내역 조회에는 historyStatus 를 돌려준다.
func mutationServer(t *testing.T, submit http.HandlerFunc, historyStatus int) (*Client, *atomic.Int32) {
	t.Helper()
	submits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/trading/orders/histories/all/pending":
			if submits.Load() > 0 {
				w.WriteHeader(historyStatus)
				return
			}
			_, _ = io.WriteString(w, `{"result":[{"stockCode":"A005930","orderedDate":"2026-09-07","orderNo":14,"tradeType":"buy","orderPrice":500,"quantity":2,"pendingQuantity":2,"orderPriceTypeCode":"00","status":"체결대기"}]}`)
		case "/api/v2/trading/my-orders/markets/kr/by-date/completed":
			_, _ = io.WriteString(w, `{"result":{"body":[]}}`)
		case "/api/v2/stock-infos/A005930":
			_, _ = io.WriteString(w, `{"result":{"symbol":"005930","name":"테스트","currency":"KRW","status":"N","market":{"code":"KSP"}}}`)
		case "/api/v1/product/stock-prices":
			_, _ = io.WriteString(w, `{"result":[{"productCode":"A005930","currency":"KRW","base":500,"close":500}]}`)
		case "/api/v2/wts/trading/order/prepare",
			"/api/v2/wts/trading/order/cancel/prepare/2026-09-07/14",
			"/api/v2/wts/trading/order/correct/prepare/2026-09-07/14":
			_, _ = io.WriteString(w, `{"result":{"orderKey":"test-key","authRequired":{"required":false}}}`)
		case "/api/v2/wts/trading/order/create",
			"/api/v3/wts/trading/order/cancel/2026-09-07/14",
			"/api/v2/wts/trading/order/correct/2026-09-07/14":
			submits.Add(1)
			submit(w, r)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return New(Config{
		HTTPClient: server.Client(), APIBaseURL: server.URL, InfoBaseURL: server.URL, CertBaseURL: server.URL,
		Session: &session.Session{
			Cookies: map[string]string{"SESSION": "test-session"},
			Headers: map[string]string{"App-Version": "test-build"},
			Storage: map[string]string{"localStorage:qr-tabId": "test-tab"},
		},
	}), submits
}

func submitEachMutation(c *Client) map[string]func() (tradingflow.MutationResult, error) {
	price := 510.0
	return map[string]func() (tradingflow.MutationResult, error){
		"place": func() (tradingflow.MutationResult, error) {
			return c.PlacePendingOrder(context.Background(), orderintent.PlaceIntent{
				Symbol: "005930", Market: "kr", Side: "buy", OrderType: "limit", Quantity: 2, Price: 500, CurrencyMode: "KRW"})
		},
		"cancel": func() (tradingflow.MutationResult, error) {
			return c.CancelPendingOrder(context.Background(), orderintent.CancelIntent{OrderID: "2026-09-07/14", Symbol: "005930"})
		},
		"amend": func() (tradingflow.MutationResult, error) {
			return c.AmendPendingOrder(context.Background(), orderintent.AmendIntent{OrderID: "2026-09-07/14", Price: &price})
		},
	}
}

func TestAcceptedMutationSurvivesHistoryFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"place", "cancel", "amend"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			c, submits := mutationServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"result":{"message":"접수 되었어요."}}`)
			}, http.StatusServiceUnavailable)
			got, err := submitEachMutation(c)[kind]()
			if err != nil || got.Kind != kind || got.Status != "unknown" || len(got.Warnings) == 0 {
				t.Fatalf("result = %+v, %v", got, err)
			}
			if submits.Load() != 1 {
				t.Fatalf("mutation submitted %d times, want exactly 1", submits.Load())
			}
		})
	}
}

func TestInterruptedSubmitReportsUnknownOutcome(t *testing.T) {
	t.Parallel()
	for name, submit := range map[string]http.HandlerFunc{
		"connection dropped": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"gateway error":      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"broken response":    func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"result":`) },
	} {
		for _, kind := range []string{"place", "cancel", "amend"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				c, submits := mutationServer(t, submit, http.StatusOK)
				_, err := submitEachMutation(c)[kind]()
				var unknown *tradingflow.OutcomeUnknownError
				if !errors.As(err, &unknown) || !strings.Contains(err.Error(), "tossctl orders completed") {
					t.Fatalf("error = %v, want unknown-outcome guidance", err)
				}
				if submits.Load() != 1 {
					t.Fatalf("mutation submitted %d times, want exactly 1", submits.Load())
				}
			})
		}
	}
}

// 서버가 분명히 거절한 요청까지 "결과 불명"으로 만들면 안 된다.
func TestRejectedSubmitIsNotUnknownOutcome(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusUnprocessableEntity} {
		for _, kind := range []string{"place", "cancel", "amend"} {
			c, _ := mutationServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }, http.StatusOK)
			_, err := submitEachMutation(c)[kind]()
			var unknown *tradingflow.OutcomeUnknownError
			if err == nil || errors.As(err, &unknown) {
				t.Errorf("%s with HTTP %d: error = %v, want a plain rejection", kind, status, err)
			}
		}
	}
}

func TestUnknownOutcomeKeepsBrokerMessage(t *testing.T) {
	t.Parallel()
	c, _ := mutationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"일시적인 오류"}`)
	}, http.StatusOK)
	_, err := submitEachMutation(c)["place"]()
	if err == nil || !strings.Contains(err.Error(), "outcome is unknown") || !strings.Contains(err.Error(), "일시적인 오류") {
		t.Fatalf("error = %v, want guidance and the broker message", err)
	}
}

// 취소해도 주문 번호가 그대로인 경우. 취소 기록이 원래 주문과 같은 번호로 오고
// 시각은 한참 전의 주문 시각일 수 있다.
func TestCancelConfirmedUnderTheSameOrderNumber(t *testing.T) {
	t.Parallel()
	const row = `{"orderedAt":"2026-09-07 09:00:00.000","orderNo":14,"stockCode":"A005930","tradeType":"buy","status":"%s","orderQuantity":10,"executedQuantity":3,"userOrderDate":"%s","orderPrice":{"krw":500}}`
	for _, tc := range []struct {
		name, orderID, status, date, want string
	}{
		{name: "canceled row", orderID: "2026-09-07/14", status: "취소", date: "2026-09-07", want: "canceled"},
		{name: "bare order number", orderID: "14", status: "취소", date: "2026-09-07", want: "canceled"},
		{name: "filled instead of canceled", orderID: "2026-09-07/14", status: "체결완료", date: "2026-09-07", want: "unknown"},
		{name: "same number on another day", orderID: "14", status: "취소", date: "2026-09-04", want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var canceled atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/trading/orders/histories/all/pending":
					if canceled.Load() {
						_, _ = io.WriteString(w, `{"result":[]}`)
						return
					}
					// 10주 중 3주가 체결돼 취소 대상은 7주다.
					_, _ = io.WriteString(w, `{"result":[{"stockCode":"A005930","orderedDate":"2026-09-07","orderNo":14,"tradeType":"buy","orderPrice":500,"quantity":10,"pendingQuantity":7,"orderPriceTypeCode":"00","status":"체결대기"}]}`)
				case "/api/v2/trading/my-orders/markets/kr/by-date/completed":
					if !canceled.Load() {
						_, _ = io.WriteString(w, `{"result":{"body":[]}}`)
						return
					}
					_, _ = fmt.Fprintf(w, `{"result":{"body":[`+row+`]}}`, tc.status, tc.date)
				case "/api/v2/wts/trading/order/cancel/prepare/2026-09-07/14":
					_, _ = io.WriteString(w, `{"result":{"orderKey":"test-key","authRequired":{"required":false}}}`)
				case "/api/v3/wts/trading/order/cancel/2026-09-07/14":
					canceled.Store(true)
					_, _ = io.WriteString(w, `{"result":{"message":"취소 되었어요."}}`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			c := New(Config{
				HTTPClient: server.Client(), APIBaseURL: server.URL, InfoBaseURL: server.URL, CertBaseURL: server.URL,
				Session: &session.Session{
					Cookies: map[string]string{"SESSION": "test-session"},
					Headers: map[string]string{"App-Version": "test-build"},
					Storage: map[string]string{"localStorage:qr-tabId": "test-tab"},
				},
			})
			got, err := c.CancelPendingOrder(context.Background(), orderintent.CancelIntent{OrderID: tc.orderID, Symbol: "005930"})
			if err != nil || got.Status != tc.want {
				t.Fatalf("result = %+v, %v; want %s", got, err, tc.want)
			}
			// 번호가 바뀌지 않았으므로 교체 기록을 남기지 않는다.
			if tc.want == "canceled" && (got.OrderID != "2026-09-07/14" || got.OriginalOrderID != "" || got.CurrentOrderID != "") {
				t.Errorf("unchanged order number reported as replaced: %+v", got)
			}
		})
	}
}
