package official

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
)

// accountServer is a loopback stand-in for the official API. accounts is what
// the lookup answers; every account header seen is recorded per request.
type accountServer struct {
	*httptest.Server
	mu       sync.Mutex
	accounts []int
	closed   map[int]bool // sequences the account-scoped endpoints refuse
	lookups  int
	scoped   []string // "METHOD path account"
}

func newAccountServer(t *testing.T, accounts ...int) *accountServer {
	t.Helper()
	s := &accountServer{accounts: accounts, closed: map[int]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
			return
		case "/api/v1/accounts":
			s.lookups++
			rows := make([]string, 0, len(s.accounts))
			for _, seq := range s.accounts {
				rows = append(rows, fmt.Sprintf(`{"accountNo":"000-0%d","accountSeq":%d,"accountType":"BROKERAGE"}`, seq, seq))
			}
			fmt.Fprintf(w, `{"result":[%s]}`, strings.Join(rows, ","))
			return
		}
		account := r.Header.Get("X-Tossinvest-Account")
		s.scoped = append(s.scoped, r.Method+" "+r.URL.Path+" "+account)
		for seq := range s.closed {
			if account == fmt.Sprint(seq) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		fmt.Fprint(w, `{"result":{"orderId":"o1","symbol":"TSLA","currency":"USD","conditionalOrderId":"c1"}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *accountServer) set(accounts ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts, s.scoped, s.lookups = accounts, nil, 0
}

// run is one CLI invocation: a new Client that shares only files with others.
func (s *accountServer) run(tokenFile string, creds Credentials, opts ...Option) *Client {
	return New(creds, tokenFile, append([]Option{WithBaseURL(s.URL), WithHTTPClient(s.Client())}, opts...)...)
}

func read(c *Client) error {
	return c.getAcct(context.Background(), "/api/v1/holdings", nil, nil)
}

func wantAccount(t *testing.T, s *accountServer, want string) {
	t.Helper()
	if len(s.scoped) == 0 {
		t.Fatal("no account-scoped request reached the server")
	}
	for _, call := range s.scoped {
		if !strings.HasSuffix(call, " "+want) {
			t.Errorf("request %q, want account %s", call, want)
		}
	}
}

var testCreds = Credentials{APIKey: "k", SecretKey: "s"}

func TestBackToBackReadsLookUpTheAccountOnce(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	for i := 0; i < 5; i++ {
		if err := read(s.run(tokenFile, testCreds)); err != nil {
			t.Fatal(err)
		}
	}
	if s.lookups != 1 {
		t.Errorf("5 commands made %d account lookups, want 1", s.lookups)
	}
	wantAccount(t, s, "1")
}

// `openapi status` probes with one client and shows the account with another.
func TestStatusStyleProbeSharesItsListing(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	if _, err := s.run(tokenFile, testCreds).Accounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seq, err := s.run(tokenFile, testCreds).ResolveAccountSeq(context.Background()); err != nil || seq != 1 {
		t.Fatalf("seq = %d, err = %v", seq, err)
	}
	if s.lookups != 1 {
		t.Errorf("lookups = %d, want 1", s.lookups)
	}
}

func TestParallelReadsLookUpTheAccountOnce(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := read(s.run(tokenFile, testCreds)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if s.lookups != 1 {
		t.Errorf("8 parallel commands made %d account lookups, want 1", s.lookups)
	}
}

// Every order write, and the lookups that guard it, must use an account this
// process resolved itself, never one remembered from an earlier command.
func TestOrdersNeverUseTheCachedAccount(t *testing.T) {
	price := 100.0
	ctx := context.Background()
	writes := map[string]func(*Client) error{
		"place": func(c *Client) error {
			_, err := c.PlaceOrder(ctx, orderintent.PlaceIntent{Symbol: "TSLA", Market: "us", Side: "buy", OrderType: "limit", Quantity: 1, Price: price, CurrencyMode: "USD"})
			return err
		},
		"cancel": func(c *Client) error {
			_, err := c.CancelOrder(ctx, orderintent.CancelIntent{OrderID: "o1", Symbol: "TSLA"})
			return err
		},
		"amend": func(c *Client) error {
			_, err := c.ModifyOrder(ctx, orderintent.AmendIntent{OrderID: "o1", Price: &price, CurrencyMode: "USD"})
			return err
		},
		"conditional place": func(c *Client) error {
			_, err := c.CreateConditionalOrder(ctx, ConditionalCreateBody{})
			return err
		},
		"conditional modify": func(c *Client) error {
			_, err := c.ModifyConditionalOrder(ctx, "c1", ConditionalModifyBody{})
			return err
		},
		"conditional cancel": func(c *Client) error { return c.CancelConditionalOrder(ctx, "c1") },
		"order lookup":       func(c *Client) error { _, err := c.OrderByID(ctx, "o1"); return err },
		"conditional lookup": func(c *Client) error { _, err := c.ConditionalOrder(ctx, "c1"); return err },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			s := newAccountServer(t, 1)
			tokenFile := filepath.Join(t.TempDir(), "t.json")
			seed := func() {
				s.set(1)
				if err := read(s.run(tokenFile, testCreds)); err != nil {
					t.Fatal(err)
				}
			}

			seed()
			s.set(2) // the key now belongs to another account
			c := s.run(tokenFile, testCreds)
			if err := read(c); err != nil { // a cached read earlier in the same process
				t.Fatal(err)
			}
			s.set(2)
			if err := write(c); err != nil {
				t.Fatal(err)
			}
			wantAccount(t, s, "2")
			if s.lookups != 1 {
				t.Errorf("lookups = %d, want 1", s.lookups)
			}

			seed()
			s.set(1, 2) // a second account appeared
			if err := write(s.run(tokenFile, testCreds)); !errors.Is(err, ErrAccountAmbiguous) {
				t.Errorf("err = %v, want ErrAccountAmbiguous", err)
			}
			if len(s.scoped) != 0 {
				t.Errorf("sent %v without knowing the account", s.scoped)
			}
		})
	}
}

func TestCachedAccountIsNotReused(t *testing.T) {
	edit := func(change func(*cachedAccountSeq)) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var entry cachedAccountSeq
			if err := json.Unmarshal(data, &entry); err != nil {
				t.Fatal(err)
			}
			change(&entry)
			data, _ = json.Marshal(entry)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		creds Credentials
		edit  func(*testing.T, string)
	}{
		"other key":    {creds: Credentials{APIKey: "k2", SecretKey: "s"}},
		"other secret": {creds: Credentials{APIKey: "k", SecretKey: "s2"}},
		"expired":      {testCreds, edit(func(e *cachedAccountSeq) { e.ResolvedAt = time.Now().Add(-accountSeqTTL) })},
		"future clock": {testCreds, edit(func(e *cachedAccountSeq) { e.ResolvedAt = time.Now().Add(time.Hour) })},
		"zero":         {testCreds, edit(func(e *cachedAccountSeq) { e.AccountSeq = 0 })},
		"corrupt": {testCreds, func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newAccountServer(t, 1)
			tokenFile := filepath.Join(t.TempDir(), "t.json")
			if err := read(s.run(tokenFile, testCreds)); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(t, AccountSeqCacheFile(tokenFile))
			}
			s.set(2)
			if err := read(s.run(tokenFile, tc.creds)); err != nil {
				t.Fatal(err)
			}
			wantAccount(t, s, "2")
		})
	}
}

func TestSeveralAccountsAreNeverCached(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	if err := read(s.run(tokenFile, testCreds)); err != nil {
		t.Fatal(err)
	}
	s.set(1, 2)
	// Any fresh listing drops the remembered single account.
	if _, err := s.run(tokenFile, testCreds).Accounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := read(s.run(tokenFile, testCreds)); !errors.Is(err, ErrAccountAmbiguous) {
			t.Fatalf("err = %v, want ErrAccountAmbiguous", err)
		}
	}
	if len(s.scoped) != 0 {
		t.Errorf("sent %v without knowing the account", s.scoped)
	}

	// A configured account wins over whatever is on disk and never looks up.
	s.set(1)
	if err := read(s.run(tokenFile, testCreds)); err != nil {
		t.Fatal(err)
	}
	s.set(1, 2)
	if err := read(s.run(tokenFile, testCreds, WithAccountSeq(2))); err != nil {
		t.Fatal(err)
	}
	wantAccount(t, s, "2")
	if s.lookups != 0 {
		t.Errorf("configured account made %d lookups, want 0", s.lookups)
	}
}

func TestRejectedCachedAccountIsLookedUpAgain(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	if err := read(s.run(tokenFile, testCreds)); err != nil {
		t.Fatal(err)
	}
	s.set(2)
	s.closed[1] = true
	if err := read(s.run(tokenFile, testCreds)); err != nil {
		t.Fatalf("read after the account changed: %v", err)
	}
	if want := []string{"GET /api/v1/holdings 1", "GET /api/v1/holdings 2"}; fmt.Sprint(s.scoped) != fmt.Sprint(want) {
		t.Errorf("requests = %v, want %v", s.scoped, want)
	}

	// The account is still right, so the error is about the request itself.
	s.set(2)
	s.closed[2] = true
	var apiErr *APIError
	if err := read(s.run(tokenFile, testCreds)); !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want the server's 404", err)
	}
	if len(s.scoped) != 1 || s.lookups != 1 {
		t.Errorf("requests = %v, lookups = %d, want one each", s.scoped, s.lookups)
	}
}

func TestAccountCacheFileIsPrivateAndHoldsNoAccountNumberOrKey(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	creds := Credentials{APIKey: "dummy-key", SecretKey: "dummy-secret"}
	if err := read(s.run(tokenFile, creds)); err != nil {
		t.Fatal(err)
	}
	path := AccountSeqCacheFile(tokenFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	for _, private := range []string{"000-01", creds.APIKey, creds.SecretKey} {
		if strings.Contains(string(data), private) {
			t.Errorf("cache contains %q: %s", private, data)
		}
	}
}
