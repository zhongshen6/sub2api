package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestArchive(t *testing.T, threshold, budget int64) *bodyArchive {
	t.Helper()
	return &bodyArchive{dir: t.TempDir(), threshold: threshold, maxBytes: budget, maxAge: 7 * 24 * time.Hour}
}

// Exercise the incremental recorder independently of JSON scanning.
func recordForTest(t *testing.T, a *bodyArchive, body string, report imageReport) (string, error) {
	t.Helper()
	r := newRecording(a, &memoryBudget{limit: defaultMemoryLimit}, t.TempDir())
	defer r.abort()
	r.write([]byte(body), make([]byte, blockBytes))
	r.finish(report)
	return r.name, r.err
}

// Selection uses post-edit size, with a strict greater-than boundary. A large
// original reduced below the threshold must not create an archive file.
func TestArchiveThresholdAndIndependentReaders(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int64
		want          bool
	}{
		{"equal", 100, 10, false}, {"below", 100, 9, false}, {"above", 100, 11, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestArchive(t, 10, 100)
			name, err := recordForTest(t, a, strings.Repeat("x", int(tc.after)), imageReport{before: tc.before, after: tc.after})
			if err != nil {
				t.Fatal(err)
			}
			if (name != "") != tc.want {
				t.Fatal("threshold mismatch")
			}
			if tc.want {
				info, err := os.Stat(filepath.Join(a.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0600 || info.Size() != tc.after {
					t.Fatal("unsafe permissions or incorrect length")
				}
			}
		})
	}
	input := `{"model":"anything","input":[{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"new"}]}`
	var forwarded bytes.Buffer
	a := newTestArchive(t, 0, 10000)
	report, err := transform(strings.NewReader(input), &forwarded, t.TempDir(), defaultMemoryLimit, a)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(a.dir, report.archiveName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved, forwarded.Bytes()) || bytes.Contains(saved, []byte(`"old"`)) {
		t.Fatal("archive differs from outgoing body")
	}
}

func TestArchiveRetentionAndFailedWrite(t *testing.T) {
	a := newTestArchive(t, 0, 30)
	oldName := filepath.Join(a.dir, "body-old.json")
	os.WriteFile(oldName, []byte("old"), 0600)
	old := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(oldName, old, old)
	unrelated := filepath.Join(a.dir, "unrelated.json")
	os.WriteFile(unrelated, []byte("keep"), 0600)
	for i := 0; i < 3; i++ {
		if _, err := recordForTest(t, a, strings.Repeat("x", 20), imageReport{after: 20}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "body-") {
			count++
		}
	}
	if count != 1 {
		t.Fatal("size retention failed")
	}
	if _, err = os.Stat(oldName); !os.IsNotExist(err) {
		t.Fatal("expired file retained")
	}
	if _, err = os.Stat(unrelated); err != nil {
		t.Fatal("unrelated file removed")
	}
	if _, err = recordForTest(t, a, "short", imageReport{after: 20}); err == nil {
		t.Fatal("short archive accepted")
	}
	entries, _ = os.ReadDir(a.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".pending-") {
			t.Fatal("partial file left behind")
		}
	}
}

// Compressed input must archive the decoded, rewritten JSON while the upstream
// receives all bytes as usual. Failure to save must not reject a valid request.
func TestArchiveHTTPIntegration(t *testing.T) {
	for _, enc := range []string{"identity", "gzip", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			a := newTestArchive(t, 10, 10000)
			var forwarded []byte
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded, _ = io.ReadAll(r.Body); w.WriteHeader(204) }))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, a))
			defer relay.Close()
			body := []byte(`{"model":"all-models","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"old"}}]},{"role":"user","content":"new"}]}`)
			req, _ := http.NewRequest("POST", relay.URL+"/v1/chat/completions", bytes.NewReader(encode(t, body, enc)))
			req.Header.Set("Content-Encoding", enc)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 204 {
				t.Fatal(res.Status)
			}
			entries, _ := os.ReadDir(a.dir)
			if len(entries) != 1 {
				t.Fatal("archive missing")
			}
			saved, _ := os.ReadFile(filepath.Join(a.dir, entries[0].Name()))
			if !bytes.Equal(saved, forwarded) || bytes.Contains(saved, []byte(`"old"`)) {
				t.Fatal("wrong archived content")
			}
		})
	}
}
