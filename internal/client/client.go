package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

const defaultAPIBaseURL = "https://wts-api.tossinvest.com"
const defaultInfoBaseURL = "https://wts-info-api.tossinvest.com"
const defaultCertBaseURL = "https://wts-cert-api.tossinvest.com"
const defaultWebBaseURL = "https://www.tossinvest.com"

// DefaultBrowserUserAgent is the User-Agent that tossctl HTTP traffic uses
// when the caller does not set one explicitly. Toss servers (wts-api,
// wts-cert-api, wts-info-api, sse-message) reject the default Go HTTP UA with
// 403, and reject requests whose UA is incoherent with the session's origin
// platform — so this is built per-OS to match the machine the login ran on
// (a hardcoded macOS UA on Windows/Linux was being refused). The normal login
// path stores the browser's exact UA on the session, which overrides this;
// this fallback covers manual `import-playwright-state` and the SSE listener.
// Exported so packages outside `client` (e.g. `internal/push`) reuse one value.
var DefaultBrowserUserAgent = browserUserAgent(runtime.GOOS)

func browserUserAgent(goos string) string {
	platform := "X11; Linux x86_64"
	switch goos {
	case "darwin":
		platform = "Macintosh; Intel Mac OS X 10_15_7"
	case "windows":
		platform = "Windows NT 10.0; Win64; x64"
	}
	return "Mozilla/5.0 (" + platform + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
}

type Config struct {
	HTTPClient    *http.Client
	APIBaseURL    string
	InfoBaseURL   string
	CertBaseURL   string
	WebBaseURL    string
	Session       *session.Session
	TradingPolicy config.Trading
}

type Client struct {
	httpClient    *http.Client
	apiBaseURL    string
	infoBaseURL   string
	certBaseURL   string
	webBaseURL    string
	session       *session.Session
	tradingPolicy config.Trading
	metadataMu    sync.Mutex
	browserTabID  string
	appVersion    string

	interestYearsMu    sync.Mutex
	interestYearsCache map[string]interestYearsCacheEntry
	interestYearsCalls map[string]*interestYearsCall
}

func New(cfg Config) *Client {
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}

	apiBaseURL := strings.TrimRight(cfg.APIBaseURL, "/")
	infoBaseURL := strings.TrimRight(cfg.InfoBaseURL, "/")
	certBaseURL := strings.TrimRight(cfg.CertBaseURL, "/")
	webBaseURL := strings.TrimRight(cfg.WebBaseURL, "/")
	if apiBaseURL == "" {
		apiBaseURL = defaultAPIBaseURL
	}
	if infoBaseURL == "" {
		infoBaseURL = defaultInfoBaseURL
	}
	if certBaseURL == "" {
		certBaseURL = defaultCertBaseURL
	}
	if webBaseURL == "" {
		webBaseURL = defaultWebBaseURL
	}

	return &Client{
		httpClient:         httpClient,
		apiBaseURL:         apiBaseURL,
		infoBaseURL:        infoBaseURL,
		certBaseURL:        certBaseURL,
		webBaseURL:         webBaseURL,
		session:            cfg.Session,
		tradingPolicy:      cfg.TradingPolicy,
		browserTabID:       inferBrowserTabID(cfg.Session),
		appVersion:         inferAppVersion(cfg.Session),
		interestYearsCache: make(map[string]interestYearsCacheEntry),
		interestYearsCalls: make(map[string]*interestYearsCall),
	}
}

var (
	// Toss moves the static asset prefix across deploys (/assets/v2 -> /assets/v3
	// on 2026-11-07); match any versioned or bare Next.js main chunk path.
	mainBundlePattern = regexp.MustCompile(`(?:/assets/v\d+)?/_next/static/chunks/main-[^"']+\.js`)
	appVersionPattern = regexp.MustCompile(`v\d{6}\.\d{4}`)
)

func inferBrowserTabID(sess *session.Session) string {
	if sess == nil {
		return newBrowserTabID()
	}
	if value := strings.TrimSpace(sess.Headers["Browser-Tab-Id"]); value != "" {
		return value
	}
	if value := strings.TrimSpace(sess.Storage["sessionStorage:WTS-BROWSER-TAB-ID"]); value != "" {
		return value
	}
	if value := strings.TrimSpace(sess.Storage["localStorage:qr-tabId"]); value != "" {
		return value
	}
	return newBrowserTabID()
}

func newBrowserTabID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "browser-tab-tossctl"
	}
	return "browser-tab-" + hex.EncodeToString(buf[:])
}

func inferAppVersion(sess *session.Session) string {
	if sess == nil {
		return ""
	}
	for name, value := range sess.Headers {
		if strings.EqualFold(name, "App-Version") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (c *Client) tradingMetadata() (browserTabID, appVersion string) {
	c.metadataMu.Lock()
	defer c.metadataMu.Unlock()
	return c.browserTabID, c.appVersion
}

func (c *Client) ensureTradingMetadata(ctx context.Context) error {
	c.metadataMu.Lock()
	defer c.metadataMu.Unlock()

	if strings.TrimSpace(c.browserTabID) == "" {
		c.browserTabID = newBrowserTabID()
	}
	if strings.TrimSpace(c.appVersion) != "" {
		return nil
	}

	accountURL := c.webBaseURL + "/account"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, accountURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", DefaultBrowserUserAgent)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return fmt.Errorf("unexpected status %d for %s", resp.StatusCode, accountURL)
	}
	html, err := readDecodedBodyCapped(resp, maxBundleBytes)
	resp.Body.Close()
	if err != nil {
		return err
	}

	mainBundle := mainBundlePattern.FindString(string(html))
	if mainBundle == "" {
		return fmt.Errorf("could not locate tossinvest main bundle")
	}
	if strings.HasPrefix(mainBundle, "/") {
		mainBundle = c.webBaseURL + mainBundle
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, mainBundle, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", DefaultBrowserUserAgent)
	resp, err = c.httpClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return fmt.Errorf("unexpected status %d for bundle %s", resp.StatusCode, mainBundle)
	}
	js, err := readDecodedBodyCapped(resp, maxBundleBytes)
	resp.Body.Close()
	if err != nil {
		return err
	}

	version := appVersionPattern.FindString(string(js))
	if version == "" {
		return fmt.Errorf("could not locate tossinvest app-version")
	}
	c.appVersion = version
	return nil
}
