package official

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
)

// orderWrites is every request that changes an order.
func orderWrites() map[string]func(*Client) error {
	price := 100.0
	ctx := context.Background()
	return map[string]func(*Client) error{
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
		"strategy delete":    func(c *Client) error { return c.DeleteStrategy(ctx, "s1") },
	}
}

// One Client stands for a long-running process such as `tossctl mcp`: it has
// already used account 1 when the accounts behind the key change.
func TestLongRunningClientRefusesOrdersWhenTheAccountIsNoLongerCertain(t *testing.T) {
	for name, write := range orderWrites() {
		for _, tc := range []struct {
			change string
			apply  func(*accountServer)
		}{
			{"second account opened", func(s *accountServer) { s.set(1, 2) }},
			{"different account", func(s *accountServer) { s.set(2) }},
			{"no account", func(s *accountServer) { s.set() }},
			{"lookup fails", func(s *accountServer) { s.set(1); s.lookupStatus = 500 }},
			{"lookup rate limited", func(s *accountServer) { s.set(1); s.lookupStatus = 429 }},
		} {
			t.Run(name+"/"+tc.change, func(t *testing.T) {
				s := newAccountServer(t, 1)
				c := s.run(filepath.Join(t.TempDir(), "t.json"), testCreds)
				if err := read(c); err != nil {
					t.Fatal(err)
				}
				tc.apply(s)
				for attempt := 1; attempt <= 2; attempt++ { // retrying must not slip through
					if err := write(c); err == nil || !strings.Contains(err.Error(), "not sent") {
						t.Errorf("attempt %d: err = %v, want a refusal saying nothing was sent", attempt, err)
					}
				}
				if len(s.scoped) != 0 {
					t.Errorf("requests sent to an uncertain account: %v", s.scoped)
				}
			})
		}
	}
}

func TestOrderWritesConfirmTheAccountOncePerWrite(t *testing.T) {
	for name, write := range orderWrites() {
		t.Run(name, func(t *testing.T) {
			s := newAccountServer(t, 1)
			c := s.run(filepath.Join(t.TempDir(), "t.json"), testCreds)
			for i := 1; i <= 3; i++ {
				if err := write(c); err != nil {
					t.Fatal(err)
				}
				if s.lookups != i {
					t.Errorf("%d writes made %d account lookups", i, s.lookups)
				}
			}
			wantAccount(t, s, "1")

			// An account the user pinned is explicit: no lookup, no refusal.
			s.set(1, 2)
			if err := write(s.run(filepath.Join(t.TempDir(), "t.json"), testCreds, WithAccountSeq(2))); err != nil {
				t.Fatal(err)
			}
			wantAccount(t, s, "2")
			if s.lookups != 0 {
				t.Errorf("pinned account made %d lookups, want 0", s.lookups)
			}
		})
	}
}

// The first account counts even when it only came from the disk cache, and a
// read that has since moved on does not make the new account acceptable.
func TestChangedAccountStaysRefusedAfterReadsMoveOn(t *testing.T) {
	s := newAccountServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	if err := read(s.run(tokenFile, testCreds)); err != nil {
		t.Fatal(err)
	}
	c := s.run(tokenFile, testCreds)
	if err := read(c); err != nil { // answered from the disk cache
		t.Fatal(err)
	}
	s.set(2)
	s.closed[1] = true
	if err := read(c); err != nil { // rejected, looked up again, now account 2
		t.Fatal(err)
	}
	s.set(2)
	if err := orderWrites()["place"](c); !errors.Is(err, ErrAccountChanged) {
		t.Fatalf("err = %v, want ErrAccountChanged", err)
	}
	if len(s.scoped) != 0 {
		t.Errorf("sent %v", s.scoped)
	}
}
