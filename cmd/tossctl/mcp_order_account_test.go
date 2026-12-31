package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// The MCP server keeps one official client for its whole life. When a second
// account is opened after an order was previewed, executing it must send nothing.
func TestMCPOrderIsRefusedWhenASecondAccountAppears(t *testing.T) {
	accounts := `{"accountNo":"000-01","accountSeq":1,"accountType":"BROKERAGE"}`
	orders := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
		case "/api/v1/accounts":
			fmt.Fprintf(w, `{"result":[%s]}`, accounts)
		case "/api/v1/orders":
			orders++
			fmt.Fprint(w, `{"result":{"orderId":"o1"}}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client := official.New(official.Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"),
		official.WithBaseURL(srv.URL), official.WithHTTPClient(srv.Client()))
	svc := trading.NewService(config.Trading{Place: true, AllowLiveOrderActions: true}, mcp.OfficialBroker{Client: client})
	ctx := context.Background()
	intent := orderintent.PlaceIntent{Symbol: "TSLA", Market: "us", Side: "buy", OrderType: "limit", Quantity: 1, Price: 100, CurrencyMode: "USD"}
	execute := func() error {
		_, err := svc.Place(ctx, intent, trading.ExecuteOptions{Execute: true, Confirm: svc.PreviewPlace(intent).ConfirmToken})
		return err
	}

	if err := execute(); err != nil || orders != 1 {
		t.Fatalf("with one account: err = %v, orders = %d", err, orders)
	}
	accounts += `,{"accountNo":"000-02","accountSeq":2,"accountType":"BROKERAGE"}`
	if err := execute(); !errors.Is(err, official.ErrAccountAmbiguous) {
		t.Errorf("err = %v, want ErrAccountAmbiguous", err)
	}
	if orders != 1 {
		t.Errorf("%d orders sent after the second account appeared, want 0", orders-1)
	}
}
