package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A shared suffix must not merge two keys, and a direct nonlocal peer must
// never be able to select another IP using a forged forwarding header.
func TestTrafficIdentity(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Real-IP", "198.51.100.4")
	r.Header.Set("X-Forwarded-For", "192.0.2.99, 198.51.100.4")
	r.Header.Set("Authorization", "Bearer first-secret-abcdef")
	ip, id, mask := requestIdentity(r)
	if ip != "198.51.100.4" || mask != "***abcdef" || len(id) != 24 {
		t.Fatal("incorrect sanitized identity")
	}
	r.Header.Set("Authorization", "Bearer other-secret-abcdef")
	_, other, _ := requestIdentity(r)
	if id == other {
		t.Fatal("keys with the same suffix merged")
	}
	r.RemoteAddr = "203.0.113.8:42"
	ip, _, _ = requestIdentity(r)
	if ip != "203.0.113.8" {
		t.Fatal("trusted a remote forwarding header")
	}
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Del("X-Real-IP")
	ip, _, _ = requestIdentity(r)
	if ip != "198.51.100.4" {
		t.Fatal("used the untrusted leftmost XFF value")
	}
	r.Header.Del("Authorization")
	r.Header.Set("X-API-Key", "tiny")
	_, _, mask = requestIdentity(r)
	if mask != "***" {
		t.Fatal("short key disclosed")
	}
}

// Restart and parallel append coverage verifies persistent, exact counters.
// The query snapshot must not parse a half-written concurrent record.
func TestTrafficPersistenceAndConcurrentQueries(t *testing.T) {
	dir := t.TempDir()
	store, err := newTrafficStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				err := store.append(trafficRecord{Started: now, Finished: now, IP: "198.51.100.4", KeyID: "test-fingerprint", KeyMask: "***abcdef", Wire: 5, Before: 20, After: 10, Images: 1, Valid: true, FilterMS: 0.5})
				if err != nil {
					t.Error(err)
				}
				if _, err = store.summary(now, 1); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	store.close()
	store, err = newTrafficStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	summary, err := store.summary(now, 1)
	if err != nil || summary.Total.Requests != 100 || summary.Total.Wire != 500 || summary.Total.Before != 2000 || summary.Total.After != 1000 || summary.Total.FilterMS != 50 || len(summary.Groups) != 1 || summary.SkippedLines != 0 {
		t.Fatalf("incorrect persisted aggregate: %+v err=%v", summary, err)
	}
}

func TestTrafficRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := "traffic-" + now.In(trafficZone).AddDate(0, 0, -7).Format("2006-01-02") + ".jsonl"
	for _, name := range []string{old, "unrelated.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := newTrafficStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	if err := store.append(trafficRecord{Finished: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, old)); !os.IsNotExist(err) {
		t.Fatal("expired metadata not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated.jsonl")); err != nil {
		t.Fatal("unrelated file removed")
	}
}

// A delayed origin response must increase total_ms without being charged to
// filter_ms. Test all encodings and include failed decoder initialization.
func TestTrafficHTTPAccounting(t *testing.T) {
	for _, enc := range []string{"identity", "gzip", "zstd", "bad-gzip"} {
		t.Run(enc, func(t *testing.T) {
			store, err := newTrafficStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.close()
			body := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"latest"}]}`)
			wire := encode(t, body, enc)
			encoding := enc
			if enc == "bad-gzip" {
				encoding, wire = "gzip", []byte("invalid compressed data")
			}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				time.Sleep(120 * time.Millisecond)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer origin.Close()
			u, _ := url.Parse(origin.URL)
			relay := httptest.NewServer(handlerWithTraffic(u, t.TempDir(), http.DefaultTransport, &counters{}, nil, 20<<20, store))
			defer relay.Close()
			req, _ := http.NewRequest("POST", relay.URL+"/v1/responses", bytes.NewReader(wire))
			req.Header.Set("Content-Encoding", encoding)
			req.Header.Set("X-Real-IP", "198.51.100.4")
			req.Header.Set("Authorization", "Bearer private-fixture-abcdef")
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			// Completion of a bodyless 204 can precede the handler's defer.
			deadline := time.Now().Add(time.Second)
			var summary trafficSummary
			for {
				summary, err = store.summary(time.Now(), 1)
				if err != nil || summary.Total.Requests == 1 || time.Now().After(deadline) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if err != nil || summary.Total.Requests != 1 || summary.Groups[0].IP != "198.51.100.4" || summary.Total.Wire != int64(len(wire)) {
				t.Fatalf("incorrect request accounting: %+v err=%v", summary, err)
			}
			if enc == "bad-gzip" {
				if response.StatusCode != 400 || summary.Total.Invalid != 1 {
					t.Fatal("bad gzip omitted from accounting")
				}
			} else if response.StatusCode != 204 || summary.Total.Before != int64(len(body)) || summary.Total.Images != 1 || summary.Total.Invalid != 0 {
				t.Fatal("incorrect body sizes or validity")
			}
			files, _ := filepath.Glob(filepath.Join(store.dir, "*.jsonl"))
			content, _ := os.ReadFile(files[0])
			if bytes.Contains(content, []byte("private-fixture")) {
				t.Fatal("raw credential stored")
			}
			var record trafficRecord
			if err := json.Unmarshal(bytes.TrimSpace(content), &record); err != nil {
				t.Fatal(err)
			}
			if enc != "bad-gzip" && (record.TotalMS < 100 || record.FilterMS >= record.TotalMS-80) {
				t.Fatalf("origin response delay counted as filter work: total=%f filter=%f", record.TotalMS, record.FilterMS)
			}
			// Statistics must be unavailable through either proxy identity header.
			for _, header := range []string{"X-Forwarded-For", "X-Real-IP"} {
				r, _ := http.NewRequest("GET", relay.URL+"/_image_ingress_stats", nil)
				r.Header.Set(header, "198.51.100.4")
				res, err := http.DefaultClient.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != 404 {
					t.Fatal("statistics exposed through proxy")
				}
			}
			res, err := http.Get(relay.URL + "/_image_ingress_stats?days=1")
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != 200 || !strings.Contains(string(data), `"requests":1`) {
				t.Fatal("local statistics unavailable")
			}
		})
	}
}
