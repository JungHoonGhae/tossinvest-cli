package official

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/atomicfile"
	"github.com/JungHoonGhae/tossinvest-cli/internal/filelock"
)

// tokenLockWait bounds how long an exchange waits for another process's
// exchange. It exceeds defaultTimeout so a slow but live exchange is waited out.
const tokenLockWait = defaultTimeout + 5*time.Second

// tokenResponse is the JSON payload returned by POST /oauth2/token.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	TokenType   string `json:"token_type"`
}

// cachedToken is persisted to cacheFile (0600).
type cachedToken struct {
	AccessToken string    `json:"access_token"`
	ExpiresAt   time.Time `json:"expires_at"`
	// KeyFingerprint binds the token to the credentials (and base URL) it
	// was issued for. A cache entry from other credentials — e.g. after a
	// key rotation or env/file switching — is discarded instead of reused.
	KeyFingerprint string `json:"key_fingerprint,omitempty"`
}

// tokenManager handles OAuth2 client_credentials token acquisition and
// caching. It is safe for concurrent use.
type tokenManager struct {
	creds     Credentials
	base      string
	cacheFile string
	hc        *http.Client

	mu    sync.Mutex
	cache *cachedToken
}

// newTokenManager constructs a tokenManager. base is the API base URL
// (e.g. "https://openapi.tossinvest.com"), cacheFile is the path where the
// token will be persisted on disk, and hc is the HTTP client to use.
func newTokenManager(creds Credentials, base, cacheFile string, hc *http.Client) *tokenManager {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &tokenManager{
		creds:     creds,
		base:      base,
		cacheFile: cacheFile,
		hc:        hc,
	}
}

// token returns a valid access token, reusing the cached one when it has not
// yet expired (using a 60-second skew) and was issued for the current
// credentials. If no valid in-memory token exists it tries to load from
// cacheFile before issuing a new exchange.
func (m *tokenManager) token(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()

	// 1. In-memory cache.
	if isStillValid(m.cache, now) {
		return m.cache.AccessToken, nil
	}

	// 2. Disk cache — only when it belongs to these credentials.
	if ct, err := m.loadCache(); err == nil && isStillValid(ct, now) && m.owns(ct) {
		m.cache = ct
		return ct.AccessToken, nil
	}

	// 3. Exchange.
	return m.exchangeUnlessShared(ctx, "")
}

// exchangeUnlessShared exchanges a new token while holding the cross-process
// lock on cacheFile, unless another process stored a usable one (other than
// rejected) in the meantime. Without the lock, processes that start together
// each exchange and revoke each other's token.
// Must be called with m.mu held.
func (m *tokenManager) exchangeUnlessShared(ctx context.Context, rejected string) (string, error) {
	lockCtx, cancel := context.WithTimeout(ctx, tokenLockWait)
	defer cancel()
	unlock, err := filelock.Lock(lockCtx, m.cacheFile)
	if err == nil {
		defer unlock()
	} else if ctx.Err() != nil {
		return "", fmt.Errorf("%w: %w", ErrTransport, err)
	}
	// Any other lock failure (unwritable cache directory, stuck holder) is not
	// fatal: like the disk cache, sharing is best-effort.

	if ct, err := m.loadCache(); err == nil && isStillValid(ct, time.Now()) && m.owns(ct) && ct.AccessToken != rejected {
		m.cache = ct
		return ct.AccessToken, nil
	}
	return m.exchange(ctx)
}

// fingerprint identifies the (key, secret, base URL) triple this manager
// exchanges with. The hash is one-way; it reveals nothing usable as a
// credential, it only distinguishes credential sets.
func (m *tokenManager) fingerprint() string {
	sum := sha256.Sum256([]byte(m.creds.APIKey + "\x00" + m.creds.SecretKey + "\x00" + m.base))
	return hex.EncodeToString(sum[:])
}

// owns reports whether the cached token was issued for this manager's
// credentials. Entries written before fingerprinting (empty) never match, so
// the first use after upgrade re-exchanges once and self-heals the format.
func (m *tokenManager) owns(ct *cachedToken) bool {
	return ct != nil && ct.KeyFingerprint != "" && ct.KeyFingerprint == m.fingerprint()
}

// isStillValid reports whether ct is non-nil and not expired, applying a
// 60-second skew so a token is refreshed slightly before it actually expires.
func isStillValid(ct *cachedToken, now time.Time) bool {
	return ct != nil && ct.ExpiresAt.Add(-60*time.Second).After(now)
}

// refresh forces a new token exchange regardless of whether a cached token is
// still valid. It updates both in-memory and disk caches on success.
// refresh replaces a token the server rejected. The API keeps one valid token
// per client and revokes the previous one on every exchange, and since
// AsyncAPI 1.2.3 it re-validates tokens on open streams too. Another tossctl
// process sharing these credentials (stream + MCP, cron) may already have
// exchanged a newer token: adopt it instead of exchanging again, or the
// processes keep revoking each other's tokens.
func (m *tokenManager) refresh(ctx context.Context, rejected string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if isStillValid(m.cache, time.Now()) && m.cache.AccessToken != rejected {
		return m.cache.AccessToken, nil
	}
	return m.exchangeUnlessShared(ctx, rejected)
}

// exchange performs the actual POST /oauth2/token request.
// Must be called with m.mu held.
func (m *tokenManager) exchange(ctx context.Context) (string, error) {
	endpoint := strings.TrimRight(m.base, "/") + "/oauth2/token"

	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", m.creds.APIKey)
	form.Set("client_secret", m.creds.SecretKey)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTransport, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := m.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer resp.Body.Close()

	body, err := readBodyCapped(resp.Body, maxJSONBodyBytes)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTransport, err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", classifyStatus(resp.StatusCode, body)
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("%w: parsing token response: %w", ErrServer, err)
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("%w: empty access_token", ErrServer)
	}

	ct := &cachedToken{
		AccessToken: tr.AccessToken,
		ExpiresAt:   time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}
	m.cache = ct
	_ = m.saveCache(ct) // best-effort; do not fail the call if disk write fails
	return ct.AccessToken, nil
}

// loadCache reads and unmarshals the cache file. Returns (nil, nil) if the
// file does not exist.
func (m *tokenManager) loadCache() (*cachedToken, error) {
	data, err := os.ReadFile(m.cacheFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		// Other read errors (e.g. permission, corruption) are returned but
		// treated as best-effort by the caller: a failed cache read should
		// never block token acquisition, it just forces a fresh exchange.
		return nil, err
	}
	var ct cachedToken
	if err := json.Unmarshal(data, &ct); err != nil {
		return nil, err
	}
	return &ct, nil
}

// saveCache persists ct to cacheFile with 0600 permissions, stamping the
// credential fingerprint first so a later manager with different credentials
// refuses the entry.
func (m *tokenManager) saveCache(ct *cachedToken) error {
	ct.KeyFingerprint = m.fingerprint()
	data, err := json.Marshal(ct)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(m.cacheFile, data, 0o600)
}
