package official

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

func TestDeleteStrategySendsOneAccountScopedDelete(t *testing.T) {
	c, requests := newStrategyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.EscapedPath() != "/api/v1/strategies/a%2Fb" || r.Header.Get("X-Tossinvest-Account") != "7" {
			t.Errorf("unexpected request %s %s account=%q", r.Method, r.URL.EscapedPath(), r.Header.Get("X-Tossinvest-Account"))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.DeleteStrategy(context.Background(), " a/b "); err != nil || *requests != 1 {
		t.Fatalf("err = %v, requests = %d", err, *requests)
	}
	for _, id := range []string{"", ".", ".."} {
		if err := c.DeleteStrategy(context.Background(), id); err == nil {
			t.Errorf("id %q must be refused", id)
		}
	}
	if *requests != 1 {
		t.Errorf("refused ids reached the server: %d requests", *requests)
	}
}

func TestDeleteStrategySeparatesRefusedFromUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		unknown bool
		want    error
	}{
		"not found":   {404, `{"error":{"code":"strategy-not-found","message":"m"}}`, false, nil},
		"in progress": {409, `{"error":{"code":"already-processing","message":"m","data":{"retryAfterSeconds":1}}}`, false, nil},
		"ended":       {422, `{"error":{"code":"modify-restricted","message":"m"}}`, false, nil},
		"blocked":     {403, orderBlockedBody, false, ErrOrderBlocked},
		"limited":     {429, ``, false, ErrRateLimited},
		"500":         {500, `{"error":{"code":"internal-error","message":"m"}}`, true, ErrServer},
		"503":         {503, ``, true, ErrServer},
		"dropped":     {0, ``, true, ErrTransport},
	} {
		t.Run(name, func(t *testing.T) {
			c, requests := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := c.DeleteStrategy(context.Background(), "strat-1")
			var unknown *trading.OutcomeUnknownError
			if err == nil || errors.As(err, &unknown) != tc.unknown || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("err = %v (unknown want %v)", err, tc.unknown)
			}
			var apiErr *APIError
			if tc.want == nil && (!errors.As(err, &apiErr) || apiErr.Code != tc.status) {
				t.Errorf("err = %v, want APIError %d", err, tc.status)
			}
			if *requests != 1 {
				t.Errorf("%d requests, a delete must be sent once", *requests)
			}
		})
	}
}

func TestDeleteStrategyTimeoutIsUnknown(t *testing.T) {
	release := make(chan struct{})
	c, requests := newStrategyTestClient(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	c.hc.Timeout = 100 * time.Millisecond
	err := c.DeleteStrategy(context.Background(), "strat-1")
	var unknown *trading.OutcomeUnknownError
	if !errors.As(err, &unknown) || *requests != 1 {
		t.Fatalf("err = %v, requests = %d", err, *requests)
	}
}

// A failure while getting a token or confirming the account never reached the
// strategy, so it must not read as "may already be deleted".
func TestDeleteStrategyFailuresBeforeSendingAreNotUnknown(t *testing.T) {
	for _, failing := range []string{"/oauth2/token", "/api/v1/accounts"} {
		for _, status := range []int{0, 500} {
			deletes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete:
					deletes++
				case r.URL.Path == failing && status == 0:
					panic(http.ErrAbortHandler)
				case r.URL.Path == failing:
					w.WriteHeader(status)
				default:
					_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
				}
			}))
			c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"),
				WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
			err := c.DeleteStrategy(context.Background(), "strat-1")
			srv.Close()
			var unknown *trading.OutcomeUnknownError
			if err == nil || errors.As(err, &unknown) || !errors.Is(err, trading.ErrNotSent) || deletes != 0 {
				t.Errorf("%s %d: err = %v, deletes = %d", failing, status, err, deletes)
			}
		}
	}
}
