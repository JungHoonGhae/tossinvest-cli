package official

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/filelock"
)

// revokingServer behaves like the real API: every exchange revokes the
// previously issued token, and a revoked token gets a 401.
type revokingServer struct {
	*httptest.Server
	mu        sync.Mutex
	exchanges int
}

func newRevokingServer(t *testing.T) *revokingServer {
	t.Helper()
	s := &revokingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			s.mu.Lock()
			s.exchanges++
			n := s.exchanges
			s.mu.Unlock()
			// Keep the exchange open long enough for the others to overlap it.
			time.Sleep(30 * time.Millisecond)
			fmt.Fprintf(w, `{"access_token":"T%d","expires_in":3600,"token_type":"Bearer"}`, n)
			return
		}
		s.mu.Lock()
		current := fmt.Sprintf("Bearer T%d", s.exchanges)
		s.mu.Unlock()
		if r.Header.Get("Authorization") != current {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"result":{}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *revokingServer) exchangeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exchanges
}

// Each Client stands in for a separate tossctl process: they share only the
// token file.
func TestConcurrentClientsShareOneExchange(t *testing.T) {
	srv := newRevokingServer(t)
	cacheFile := filepath.Join(t.TempDir(), "t.json")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			c := New(Credentials{APIKey: "k", SecretKey: "s"}, cacheFile, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
			<-start
			if err := c.get(context.Background(), "/data", nil, nil); err != nil {
				t.Errorf("client %d: %v", i, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := srv.exchangeCount(); got != 1 {
		t.Fatalf("processes must share one exchange, got %d", got)
	}
}

func TestConcurrentRefreshesShareOneExchange(t *testing.T) {
	srv := newRevokingServer(t)
	cacheFile := filepath.Join(t.TempDir(), "t.json")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			m := newTokenManager(Credentials{APIKey: "k", SecretKey: "s"}, srv.URL, cacheFile, srv.Client())
			m.cache = &cachedToken{AccessToken: "REJECTED", ExpiresAt: time.Now().Add(time.Hour)}
			<-start
			if tok, err := m.refresh(context.Background(), "REJECTED"); err != nil || tok != "T1" {
				t.Errorf("manager %d: got %q, %v", i, tok, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := srv.exchangeCount(); got != 1 {
		t.Fatalf("processes must share one exchange, got %d", got)
	}
}

func TestTokenWaitHonorsCancellation(t *testing.T) {
	srv := newRevokingServer(t)
	cacheFile := filepath.Join(t.TempDir(), "t.json")
	unlock, err := filelock.Lock(context.Background(), cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	m := newTokenManager(Credentials{APIKey: "k", SecretKey: "s"}, srv.URL, cacheFile, srv.Client())
	if _, err := m.token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the caller's deadline, got %v", err)
	}
	if got := srv.exchangeCount(); got != 0 {
		t.Fatalf("must not exchange while another process holds the lock, got %d", got)
	}
}

// The disk cache is best-effort, so an unusable cache directory must not stop
// a token from being issued.
func TestTokenIsIssuedWhenTheLockFileCannotBeCreated(t *testing.T) {
	srv := newRevokingServer(t)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := newTokenManager(Credentials{APIKey: "k", SecretKey: "s"}, srv.URL, filepath.Join(notADir, "t.json"), srv.Client())
	if tok, err := m.token(context.Background()); err != nil || tok != "T1" {
		t.Fatalf("got %q, %v", tok, err)
	}
}
