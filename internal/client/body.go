package client

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
)

const maxJSONBodyBytes = 8 << 20

const maxBundleBytes = 64 << 20

func readBodyCapped(r io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("response body exceeds %d bytes", max)
	}
	return data, nil
}

// readDecodedBodyCapped reads a response body capped at max bytes, handling
// Content-Encoding values that Go's net/http transport does not auto-decode
// (notably brotli, which Toss's static asset CDN serves regardless of
// Accept-Encoding). Both compressed wire input and expanded output are capped.
func readDecodedBodyCapped(resp *http.Response, max int64) ([]byte, error) {
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch enc {
	case "", "identity":
		return readBodyCapped(resp.Body, max)
	case "gzip":
		gr, err := gzip.NewReader(io.LimitReader(resp.Body, max+1))
		if err != nil {
			return nil, fmt.Errorf("invalid gzip response body: %w", err)
		}
		defer gr.Close()
		return readBodyCapped(gr, max)
	case "br":
		br := brotli.NewReader(io.LimitReader(resp.Body, max+1))
		data, err := readBodyCapped(br, max)
		if err != nil {
			return nil, fmt.Errorf("invalid brotli response body: %w", err)
		}
		return data, nil
	default:
		return nil, fmt.Errorf("unsupported content-encoding %q", enc)
	}
}
