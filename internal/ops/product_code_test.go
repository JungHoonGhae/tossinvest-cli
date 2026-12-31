package ops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
)

// search_stocks returns Toss product codes such as A005930, and agents pass them
// on. Every operation that takes a stock must send the official API 005930.
func TestOperationsSendTheOfficialSpellingOfAProductCode(t *testing.T) {
	t.Parallel()
	for id, args := range map[string]map[string]any{
		"prices":            {"symbols": []any{"A005930"}},
		"stocks":            {"symbols": []any{"A005930"}},
		"quote":             {"symbol": "A005930"},
		"quote_chart":       {"symbol": "A005930", "interval": "1m"},
		"orderbook":         {"symbol": "A005930"},
		"trades":            {"symbol": "A005930"},
		"candles":           {"symbol": "A005930", "interval": "1d"},
		"price_limits":      {"symbol": "A005930"},
		"warnings":          {"symbol": "A005930"},
		"commissions":       {"symbol": "A005930"},
		"sellable_quantity": {"symbol": "A005930"},
		"trading_flows":     {"symbol": "A005930"},
		"stock_supply":      {"symbol": "A005930"},
		"holdings":          {"symbol": "A005930"},
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			var sent []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth2/token":
					_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
				case "/api/v1/accounts":
					_, _ = w.Write([]byte(`{"result":[{"accountNo":"000","accountSeq":1,"accountType":"BROKERAGE"}]}`))
				default:
					sent = append(sent, r.URL.String())
					http.Error(w, `{"error":{"code":"dummy"}}`, http.StatusNotFound)
				}
			}))
			defer srv.Close()
			off := officialClientFor(t, srv)
			deps := &Deps{
				Client: off,
				WTS:    hybrid.New(tossclient.New(tossclient.Config{}), off, hybrid.Policy{Prefer: "auto"}, nil),
				Auth:   AuthStatus{Official: BackendStatus{Connected: true}, WTS: BackendStatus{Connected: true}},
			}
			_, _ = NewCatalog().Call(context.Background(), deps, id, args)
			if len(sent) == 0 {
				t.Fatal("no official request")
			}
			for _, url := range sent {
				if !strings.Contains(url, "005930") || strings.Contains(url, "A005930") {
					t.Errorf("sent %s", url)
				}
			}
		})
	}
}
