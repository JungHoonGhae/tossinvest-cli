package official

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/atomicfile"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/filelock"
)

// accountSeqTTL bounds how long reads keep using a sole account after another
// one was opened. It only has to span commands run back to back.
const accountSeqTTL = 5 * time.Minute

// accountSeqLockWait bounds how long a read waits for another process's
// lookup, which may itself wait out maxAccountLookupWait.
const accountSeqLockWait = maxAccountLookupWait + 2*time.Second

// cachedAccountSeq is persisted (0600) next to the token so that consecutive
// CLI runs do not each spend the 1 request/second ACCOUNT limit.
//
// Only reads use it. Orders, and the lookups that guard them, always resolve
// the account themselves (see ensureAccountSeq): a stale value there could
// send an order to another account.
type cachedAccountSeq struct {
	AccountSeq     int       `json:"account_seq"`
	ResolvedAt     time.Time `json:"resolved_at"`
	KeyFingerprint string    `json:"key_fingerprint"`
}

// AccountSeqCacheFile returns the account cache path that goes with tokenFile.
func AccountSeqCacheFile(tokenFile string) string {
	return strings.TrimSuffix(tokenFile, ".json") + "-account.json"
}

func (c *Client) accountSeqFile() string { return AccountSeqCacheFile(c.tm.cacheFile) }

// loadAccountSeq returns the cached sequence when it is recent and was
// resolved with these credentials.
func (c *Client) loadAccountSeq() (int, bool) {
	data, err := os.ReadFile(c.accountSeqFile())
	if err != nil {
		return 0, false
	}
	var entry cachedAccountSeq
	if json.Unmarshal(data, &entry) != nil {
		return 0, false
	}
	age := time.Since(entry.ResolvedAt)
	if entry.AccountSeq <= 0 || age < 0 || age >= accountSeqTTL || entry.KeyFingerprint != c.tm.fingerprint() {
		return 0, false
	}
	return entry.AccountSeq, true
}

// rememberAccounts records a listing requested at requestedAt. Anything but a
// single account is ambiguous, so it drops the entry instead. Best-effort: a
// failed write only costs the next command a lookup.
func (c *Client) rememberAccounts(accts []domain.Account, requestedAt time.Time) {
	path := c.accountSeqFile()
	if len(accts) != 1 {
		_ = os.Remove(path)
		return
	}
	seq, err := strconv.Atoi(accts[0].ID)
	if err != nil || seq <= 0 {
		_ = os.Remove(path)
		return
	}
	data, err := json.Marshal(cachedAccountSeq{AccountSeq: seq, ResolvedAt: requestedAt, KeyFingerprint: c.tm.fingerprint()})
	if err != nil {
		return
	}
	_ = atomicfile.WriteFile(path, data, 0o600)
}

// readAccountSeq is ensureAccountSeq for reads: it may answer from the disk
// cache, and then reports cached=true. Parallel commands share one lookup.
func (c *Client) readAccountSeq(ctx context.Context) (seq int, cached bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accountSeq != 0 {
		return c.accountSeq, false, nil
	}
	if seq, ok := c.loadAccountSeq(); ok {
		return seq, true, nil
	}
	lockCtx, cancel := context.WithTimeout(ctx, accountSeqLockWait)
	defer cancel()
	// Sharing is best-effort: without the lock this process looks up itself.
	if unlock, err := filelock.Lock(lockCtx, c.accountSeqFile()); err == nil {
		defer unlock()
		if seq, ok := c.loadAccountSeq(); ok {
			return seq, true, nil
		}
	}
	seq, err = c.resolveAccountSeqLocked(ctx)
	return seq, false, err
}

// getAcct is a GET with the X-Tossinvest-Account header, for account-scoped
// reads. It may use the cached account; reads an order depends on must use
// getAcctFresh instead.
func (c *Client) getAcct(ctx context.Context, path string, q url.Values, out any) error {
	seq, cached, err := c.readAccountSeq(ctx)
	if err != nil {
		return err
	}
	err = c.getForAccount(ctx, seq, path, q, out)
	var apiErr *APIError
	if !cached || (!errors.As(err, &apiErr) && !errors.Is(err, ErrAuth)) {
		return err
	}
	// The server refused the request. If that is because the account changed,
	// the cached value is the cause: look it up and retry only when it differs.
	fresh, lookupErr := c.ensureAccountSeq(ctx)
	if errors.Is(lookupErr, ErrAccountAmbiguous) {
		return lookupErr
	}
	if lookupErr != nil || fresh == seq {
		return err
	}
	return c.getForAccount(ctx, fresh, path, q, out)
}

// getAcctFresh is getAcct without the disk cache. Order lookups use it because
// cancel and amend verify the live order through them before writing.
func (c *Client) getAcctFresh(ctx context.Context, path string, q url.Values, out any) error {
	seq, err := c.ensureAccountSeq(ctx)
	if err != nil {
		return err
	}
	return c.getForAccount(ctx, seq, path, q, out)
}

func (c *Client) getForAccount(ctx context.Context, seq int, path string, q url.Values, out any) error {
	return c.getWithHeaders(ctx, path, q, map[string]string{"X-Tossinvest-Account": strconv.Itoa(seq)}, out)
}
