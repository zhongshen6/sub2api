package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Keep the upload open after two complete turns. The origin must receive an
// already cleaned prefix before the client supplies the end of its request.
func TestUploadStreamsBeforeEOF(t *testing.T) {
	for _, enc := range []string{"identity", "gzip", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			prefixSeen := make(chan struct{}, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				buf := make([]byte, 4096)
				if _, err := io.ReadFull(r.Body, buf); err == nil {
					prefixSeen <- struct{}{}
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if bytes.Contains(body, []byte("old-image")) {
					t.Error("history retained")
				}
				w.WriteHeader(204)
			}))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, nil))
			defer relay.Close()
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			req, _ := http.NewRequest("POST", relay.URL+"/v1/responses", r)
			req.Header.Set("Content-Encoding", enc)
			result := make(chan error, 1)
			go func() {
				res, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
				if err == nil {
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
					if res.StatusCode != 204 {
						err = io.ErrUnexpectedEOF
					}
				}
				result <- err
			}()
			var out io.WriteCloser = w
			var flush func() error = func() error { return nil }
			switch enc {
			case "gzip":
				g := gzip.NewWriter(w)
				out, flush = g, g.Flush
			case "zstd":
				z, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}
				out, flush = z, z.Flush
			}
			prefix := `{"input":[{"role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("x", 100000) + `"},{"type":"input_image","image_url":"old-image"}]},{"role":"user","content":"latest"}`
			if _, err := io.WriteString(out, prefix); err != nil {
				t.Fatal(err)
			}
			if err := flush(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-prefixSeen:
			case <-time.After(2 * time.Second):
				t.Fatal("origin waited for complete upload")
			}
			io.WriteString(out, `]}`)
			out.Close()
			w.Close()
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A failed decoder or JSON scan must abort the outgoing chunked request.
// A partial prefix must never look like a complete, successfully read body.
func TestInvalidStreamAbortsOriginAndArchive(t *testing.T) {
	body := []byte(`{"input":[{"role":"user","content":"` + strings.Repeat("x", 100000) + `"},{"role":"user","content":"latest"}]}`)
	for _, kind := range []string{"json", "gzip-checksum", "gzip-truncated", "zstd-truncated"} {
		t.Run(kind, func(t *testing.T) {
			enc, wire := "identity", append([]byte(nil), body...)
			switch kind {
			case "json":
				wire = wire[:len(wire)-1]
			case "gzip-checksum":
				enc = "gzip"
				wire = encode(t, body, enc)
				wire[len(wire)-8] ^= 1
			case "gzip-truncated":
				enc = "gzip"
				wire = encode(t, body, enc)
				wire = wire[:len(wire)-3]
			case "zstd-truncated":
				enc = "zstd"
				wire = encode(t, body, enc)
				wire = wire[:len(wire)-1]
			}
			readErr := make(chan error, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := io.Copy(io.Discard, r.Body)
				readErr <- err
				w.WriteHeader(400)
			}))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			a := newTestArchive(t, 100, 1000000)
			relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, a))
			defer relay.Close()
			req, _ := http.NewRequest("POST", relay.URL+"/v1/responses", bytes.NewReader(wire))
			req.Header.Set("Content-Encoding", enc)
			res, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode < 400 {
				t.Fatal("bad stream accepted")
			}
			select {
			case err := <-readErr:
				if err == nil {
					t.Fatal("origin received normal EOF for bad stream")
				}
			case <-time.After(time.Second):
				t.Fatal("origin connection remained open")
			}
			entries, _ := os.ReadDir(a.dir)
			if len(entries) != 0 {
				t.Fatal("partial diagnostic body retained")
			}
		})
	}
}

// Early authorization responses must cancel an incomplete client upload.
func TestEarlyOriginRejection(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Connection", "close")
		w.WriteHeader(401)
		w.(http.Flusher).Flush()
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	stats := &counters{}
	relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, stats, nil))
	defer relay.Close()
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	go func() { io.WriteString(w, `{"input":[`) }()
	req, _ := http.NewRequest("POST", relay.URL+"/v1/responses", r)
	res, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal(res.Status)
	}
	w.Close()
	deadline := time.Now().Add(time.Second)
	for stats.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if stats.active.Load() != 0 {
		t.Fatal("upload goroutine did not exit")
	}
}

// Synthetic large input proves the configured body budget independently of
// decoder/runtime memory. Retention is also tested with its prefix enabled.
func TestLargeHistoryBufferBudget(t *testing.T) {
	body := `{"input":[{"role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("x", 3<<20) + `"},{"type":"input_image","image_url":"` + strings.Repeat("a", 27<<20) + `"}]},{"role":"user","content":"latest"}]}`
	for _, record := range []bool{false, true} {
		var a *bodyArchive
		if record {
			a = newTestArchive(t, 10000000, 1000000000)
		}
		report, err := transform(strings.NewReader(body), io.Discard, t.TempDir(), defaultMemoryLimit, a)
		if err != nil {
			t.Fatal(err)
		}
		if report.memoryPeak > defaultMemoryLimit || report.replaced != 1 || report.after > 4<<20 {
			t.Fatalf("incorrect large body report: %+v", report)
		}
		t.Logf("archive=%t before=%d after=%d buffer_peak=%d spilled=%d", record, report.before, report.after, report.memoryPeak, report.diskBytes)
	}
}
