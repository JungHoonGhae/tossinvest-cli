package client

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/andybalholm/brotli"
)

func compressBrotli(t *testing.T, raw string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := brotli.NewWriter(&buf)
	if _, err := w.Write([]byte(raw)); err != nil {
		t.Fatalf("brotli write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("brotli close: %v", err)
	}
	return buf.Bytes()
}

func compressGzip(t *testing.T, raw string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(raw)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestBrowserUserAgentMatchesPlatform(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"darwin":  "Macintosh; Intel Mac OS X 10_15_7",
		"windows": "Windows NT 10.0; Win64; x64",
		"linux":   "X11; Linux x86_64",
		"freebsd": "X11; Linux x86_64", // unknown OS falls back to the Linux token
	}

	for goos, want := range cases {
		ua := browserUserAgent(goos)
		if !strings.Contains(ua, want) {
			t.Errorf("browserUserAgent(%q) = %q, want platform token %q", goos, ua, want)
		}
		if !strings.HasPrefix(ua, "Mozilla/5.0 (") || !strings.Contains(ua, "Chrome/") {
			t.Errorf("browserUserAgent(%q) = %q, not a plausible Chrome UA", goos, ua)
		}
	}
}

func TestDefaultBrowserUserAgentUsesHostPlatform(t *testing.T) {
	t.Parallel()

	if DefaultBrowserUserAgent != browserUserAgent(runtime.GOOS) {
		t.Fatalf("DefaultBrowserUserAgent = %q, want host-platform UA %q", DefaultBrowserUserAgent, browserUserAgent(runtime.GOOS))
	}
}

func TestEnsureTradingMetadataAssetsV3Brotli(t *testing.T) {
	t.Parallel()

	var accountHits atomic.Int32
	var bundleHits atomic.Int32
	brJS := compressBrotli(t, `/* bundle */ const appVersion="v261201.1641";`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotUA := r.Header.Get("User-Agent"); gotUA != DefaultBrowserUserAgent {
			t.Errorf("unexpected User-Agent on %s: got %q want %q", r.URL.Path, gotUA, DefaultBrowserUserAgent)
		}
		switch r.URL.Path {
		case "/account":
			accountHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><script src="/assets/v3/_next/static/chunks/main-2c9fa716d3bcb700.js"></script></html>`))
		case "/assets/v3/_next/static/chunks/main-2c9fa716d3bcb700.js":
			bundleHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(brJS)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{
		HTTPClient: srv.Client(),
		WebBaseURL: srv.URL,
	})
	if err := c.ensureTradingMetadata(context.Background()); err != nil {
		t.Fatalf("ensureTradingMetadata returned error: %v", err)
	}
	if _, ver := c.tradingMetadata(); ver != "v261201.1641" {
		t.Fatalf("appVersion = %q, want v261201.1641", ver)
	}

	// Second call must use the cached appVersion without hitting the server again.
	if err := c.ensureTradingMetadata(context.Background()); err != nil {
		t.Fatalf("second ensureTradingMetadata returned error: %v", err)
	}
	if accountHits.Load() != 1 || bundleHits.Load() != 1 {
		t.Fatalf("expected 1 fetch each, got account=%d bundle=%d", accountHits.Load(), bundleHits.Load())
	}
}

func TestEnsureTradingMetadataPrefixesAndEncodings(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		bundlePath string
		htmlEnc    string
		bundleEnc  string
	}{
		{
			name:       "v2 plain",
			bundlePath: "/assets/v2/_next/static/chunks/main-legacy.js",
		},
		{
			name:       "v4 gzip explicit",
			bundlePath: "/assets/v4/_next/static/chunks/main-future.js",
			htmlEnc:    "gzip",
			bundleEnc:  "gzip",
		},
		{
			name:       "bare next prefix brotli html and js",
			bundlePath: "/_next/static/chunks/main-bare.js",
			htmlEnc:    "br",
			bundleEnc:  "br",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			htmlRaw := `<script src="` + tc.bundlePath + `"></script>`
			jsRaw := `window.__APP_VERSION__="v261202.0900";`

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var raw, enc string
				switch r.URL.Path {
				case "/account":
					raw, enc = htmlRaw, tc.htmlEnc
				case tc.bundlePath:
					raw, enc = jsRaw, tc.bundleEnc
				default:
					http.NotFound(w, r)
					return
				}
				switch enc {
				case "gzip":
					w.Header().Set("Content-Encoding", "gzip")
					_, _ = w.Write(compressGzip(t, raw))
				case "br":
					w.Header().Set("Content-Encoding", "br")
					_, _ = w.Write(compressBrotli(t, raw))
				default:
					_, _ = w.Write([]byte(raw))
				}
			}))
			defer srv.Close()

			// Disable transport auto-decompression to ensure readDecodedBodyCapped
			// itself decodes gzip as well as brotli.
			tr := srv.Client().Transport.(*http.Transport).Clone()
			tr.DisableCompression = true
			c := New(Config{
				HTTPClient: &http.Client{Transport: tr},
				WebBaseURL: srv.URL,
			})
			if err := c.ensureTradingMetadata(context.Background()); err != nil {
				t.Fatalf("ensureTradingMetadata(%s) failed: %v", tc.name, err)
			}
			if _, ver := c.tradingMetadata(); ver != "v261202.0900" {
				t.Fatalf("appVersion = %q, want v261202.0900", ver)
			}
		})
	}
}

func TestEnsureTradingMetadataErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantSubstr string
	}{
		{
			name: "missing main bundle",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><script src="/assets/v3/_next/static/chunks/webpack-123.js"></script></html>`))
			},
			wantSubstr: "could not locate tossinvest main bundle",
		},
		{
			name: "corrupt brotli bundle",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/account" {
					_, _ = w.Write([]byte(`<script src="/assets/v3/_next/static/chunks/main-bad.js"></script>`))
					return
				}
				w.Header().Set("Content-Encoding", "br")
				_, _ = w.Write([]byte("not-valid-brotli-stream"))
			},
			wantSubstr: "brotli",
		},
		{
			name: "unsupported encoding",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/account" {
					_, _ = w.Write([]byte(`<script src="/assets/v3/_next/static/chunks/main-zstd.js"></script>`))
					return
				}
				w.Header().Set("Content-Encoding", "zstd")
				_, _ = w.Write([]byte("opaque"))
			},
			wantSubstr: "unsupported content-encoding",
		},
		{
			name: "missing app version",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/account" {
					_, _ = w.Write([]byte(`<script src="/assets/v3/_next/static/chunks/main-noversion.js"></script>`))
					return
				}
				w.Header().Set("Content-Encoding", "br")
				_, _ = w.Write(compressBrotli(t, `console.log("no version here");`))
			},
			wantSubstr: "could not locate tossinvest app-version",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			c := New(Config{
				HTTPClient: srv.Client(),
				WebBaseURL: srv.URL,
			})
			err := c.ensureTradingMetadata(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantSubstr, err)
			}
		})
	}
}
