package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

// 미국 주식 정정에서 `--price 200` 이 200달러인지 200원인지는 사용자가 정한다.
func TestAmendPendingOrderCurrency(t *testing.T) {
	t.Parallel()
	price, quantity := 200.0, 3.0
	for _, tc := range []struct {
		name, stockCode string
		infoCurrency    string // 비우면 종목 시장의 통화
		intent          orderintent.AmendIntent
		wantPrice       float64 // 0 = 전송 전에 거절
		wantRateReads   int
	}{
		{name: "US without currency is refused", stockCode: "US20220809012", intent: orderintent.AmendIntent{Price: &price}},
		{name: "US in USD is sent as is", stockCode: "US20220809012", intent: orderintent.AmendIntent{Price: &price, CurrencyMode: "USD"}, wantPrice: 200},
		{name: "US in KRW is converted", stockCode: "US20220809012", intent: orderintent.AmendIntent{Price: &price, CurrencyMode: "KRW"}, wantPrice: 0.1429, wantRateReads: 1},
		{name: "US quantity only keeps the order price", stockCode: "US20220809012", intent: orderintent.AmendIntent{Quantity: &quantity}, wantPrice: 150.5, wantRateReads: 1},
		{name: "KR without currency is unchanged", stockCode: "A005930", intent: orderintent.AmendIntent{Price: &price}, wantPrice: 200},
		{name: "KR in USD is refused", stockCode: "A005930", intent: orderintent.AmendIntent{Price: &price, CurrencyMode: "USD"}},
		{name: "KR stock misread as US is refused", stockCode: "AABC1N0", infoCurrency: "KRW", intent: orderintent.AmendIntent{Price: &price, CurrencyMode: "USD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			market := orderintent.InferMarketFromStockCode(tc.stockCode)
			currency := tc.infoCurrency
			if currency == "" {
				currency = map[string]string{"kr": "KRW", "us": "USD"}[market]
			}
			var sent []float64
			rateReads, corrected := 0, false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/trading/orders/histories/all/pending":
					orderNo, krw := "13", "210700"
					if corrected {
						orderNo, krw = "14", "280000"
						if market == "kr" {
							krw = "200"
						}
					}
					decoy := ""
					if corrected {
						// 그 사이 같은 종목·방향으로 들어온 다른 주문. 수량이 다르다.
						decoy = `{"stockCode":"` + tc.stockCode + `","orderedDate":"2026-03-11","orderNo":15,"tradeType":"buy","orderPrice":1,"quantity":9,"pendingQuantity":9,"orderPriceTypeCode":"00","status":"체결대기"},`
					}
					_, _ = io.WriteString(w, `{"result":[`+decoy+`{"stockCode":"`+tc.stockCode+`","orderedDate":"2026-03-11","orderNo":`+orderNo+`,"tradeType":"buy","orderPrice":`+krw+`,"orderUsdPrice":150.5,"quantity":1,"pendingQuantity":1,"orderPriceTypeCode":"00","status":"체결대기"}]}`)
				case "/api/v2/trading/my-orders/markets/" + market + "/by-date/completed":
					_, _ = io.WriteString(w, `{"result":{"body":[]}}`)
				case "/api/v2/stock-infos/" + tc.stockCode:
					_, _ = io.WriteString(w, `{"result":{"symbol":"TEST","name":"TEST","currency":"`+currency+`","market":{"code":"TST"}}}`)
				case "/api/v1/exchange/usd/base-exchange-rate":
					rateReads++
					_, _ = io.WriteString(w, `{"result":{"rate":1400}}`)
				case "/api/v2/wts/trading/order/correct/prepare/2026-03-11/13", "/api/v2/wts/trading/order/correct/2026-03-11/13":
					var body struct {
						Price float64 `json:"price"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					sent = append(sent, body.Price)
					corrected = !strings.Contains(r.URL.Path, "/prepare/")
					_, _ = io.WriteString(w, `{"result":{"orderKey":"k","message":"주문 수정 되었어요."}}`)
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
			tc.intent.OrderID = "13"
			result, err := c.AmendPendingOrder(context.Background(), tc.intent)
			if rateReads != tc.wantRateReads {
				t.Errorf("exchange rate reads = %d, want %d", rateReads, tc.wantRateReads)
			}
			if tc.wantPrice == 0 {
				if err == nil || len(sent) != 0 {
					t.Fatalf("must be refused before any submit: err=%v, sent=%v", err, sent)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(sent) != 2 || sent[0] != tc.wantPrice || sent[1] != tc.wantPrice {
				t.Errorf("sent prices = %v, want %v twice", sent, tc.wantPrice)
			}
			// 달러로 낸 정정도 내역(원화 표시)에서 새 주문을 찾아야 한다.
			if tc.intent.CurrencyMode == "USD" && (result.Status != "amended_pending" || result.CurrentOrderID != "2026-03-11/14") {
				t.Errorf("USD amend was not reconciled: %+v", result)
			}
		})
	}
}
