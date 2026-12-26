package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Generate the attachment incrementally, without a large fixture allocation.
type attachmentReader struct{}

func (attachmentReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'A'
	}
	return len(p), nil
}

// Exercise the real HTTP handler: identity exceeds the former wire cap, while
// gzip/zstd expand past the former decoded cap. Only a small JSON reaches origin.
func TestLargeHistoryRequest(t *testing.T) {
	const imageBytes = 65 << 20
	for _, enc := range []string{"identity", "gzip", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			stats := &counters{}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
				if err != nil || len(body) >= 4096 || !json.Valid(body) || !strings.Contains(string(body), `"current"`) {
					t.Errorf("invalid cleaned request: bytes=%d err=%v", len(body), err)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			relay := httptest.NewServer(handlerWithMemory(u, t.TempDir(), http.DefaultTransport, stats, nil, 20<<20))
			defer relay.Close()
			source := io.MultiReader(
				strings.NewReader(`{"model":"any-model","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,`),
				io.LimitReader(attachmentReader{}, imageBytes),
				strings.NewReader(`"}]},{"role":"user","content":"current"}]}`),
			)
			var body io.ReadCloser = io.NopCloser(source)
			if enc != "identity" {
				reader, writer := io.Pipe()
				body = reader
				go func() {
					var compressor io.WriteCloser
					if enc == "gzip" {
						compressor = gzip.NewWriter(writer)
					} else {
						var err error
						compressor, err = zstd.NewWriter(writer, zstd.WithEncoderConcurrency(1))
						if err != nil {
							writer.CloseWithError(err)
							return
						}
					}
					_, err := io.Copy(compressor, source)
					if closeErr := compressor.Close(); err == nil {
						err = closeErr
					}
					writer.CloseWithError(err)
				}()
			}
			defer body.Close()
			req, _ := http.NewRequest(http.MethodPost, relay.URL+"/v1/responses", body)
			req.Header.Set("Content-Encoding", enc)
			client := &http.Client{Timeout: 30 * time.Second}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				t.Fatalf("large request rejected: %s", response.Status)
			}
			// Handler counters are published after the outgoing response completes.
			deadline := time.Now().Add(time.Second)
			for stats.active.Load() != 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if stats.before.Load() <= imageBytes || stats.after.Load() >= 4096 || stats.images.Load() != 1 || stats.active.Load() != 0 {
				t.Fatalf("unexpected counters: before=%d after=%d images=%d active=%d", stats.before.Load(), stats.after.Load(), stats.images.Load(), stats.active.Load())
			}
		})
	}
}
