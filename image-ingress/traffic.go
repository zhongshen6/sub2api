package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var trafficZone = time.FixedZone("Asia/Shanghai", 8*60*60)

// Per-request metadata only. Credentials, headers and bodies are never stored.
// Wire bytes exclude HTTP headers, TLS, TCP retries and response traffic.
type trafficRecord struct {
	Started     time.Time `json:"started"`
	Finished    time.Time `json:"finished"`
	IP          string    `json:"ip"`
	KeyID       string    `json:"key_id"`
	KeyMask     string    `json:"key_mask"`
	Path        string    `json:"path"`
	Encoding    string    `json:"encoding"`
	Wire        int64     `json:"wire_bytes"`
	Before      int64     `json:"before_bytes"`
	After       int64     `json:"after_bytes"`
	Images      int       `json:"images_removed"`
	Prompt      bool      `json:"prompt_appended"`
	PromptBytes int64     `json:"prompt_bytes"`
	Status      int       `json:"status"`
	Valid       bool      `json:"valid"`
	Canceled    bool      `json:"canceled"`
	TotalMS     float64   `json:"total_ms"`
	FilterMS    float64   `json:"filter_ms"`
	ReadWaitMS  float64   `json:"read_wait_ms"`
	WriteWaitMS float64   `json:"write_wait_ms"`
}

type trafficContextKey struct{}

// Timing only the underlying reads excludes decoder CPU from input waiting.
// Pipe writes are timed separately because downstream backpressure can stall.
type timedReader struct {
	reader io.Reader
	wait   time.Duration
}

func (r *timedReader) Read(p []byte) (int, error) {
	start := time.Now()
	n, err := r.reader.Read(p)
	r.wait += time.Since(start)
	return n, err
}

type timedWriter struct {
	writer io.Writer
	wait   time.Duration
}

func (w *timedWriter) Write(p []byte) (int, error) {
	start := time.Now()
	n, err := w.writer.Write(p)
	w.wait += time.Since(start)
	return n, err
}

func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

// A single append-only daily file avoids retaining an unbounded client map.
// Rotation keeps seven local calendar days; queries aggregate on demand.
type trafficStore struct {
	mu   sync.Mutex
	dir  string
	day  string
	file *os.File
}

func newTrafficStore(dir string) (*trafficStore, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	return &trafficStore{dir: dir}, nil
}

func (s *trafficStore) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		s.file.Close()
		s.file = nil
	}
}

func (s *trafficStore) append(record trafficRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	day := record.Finished.In(trafficZone).Format("2006-01-02")
	if s.file == nil || day != s.day {
		if s.file != nil {
			s.file.Close()
			s.file = nil
		}
		f, err := os.OpenFile(filepath.Join(s.dir, "traffic-"+day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		s.file, s.day = f, day
		// Own only dated traffic files. Other files and symlinks are untouched.
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return err
		}
		cutoff := record.Finished.In(trafficZone).AddDate(0, 0, -6).Format("2006-01-02")
		for _, entry := range entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || !strings.HasPrefix(name, "traffic-") || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			date := strings.TrimSuffix(strings.TrimPrefix(name, "traffic-"), ".jsonl")
			if _, err := time.Parse("2006-01-02", date); err == nil && date < cutoff {
				if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
					return err
				}
			}
		}
	}
	data = append(data, '\n')
	n, err := s.file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}

// Trust proxy identity only from the local reverse proxy. X-Real-IP is set
// by both deployed proxies; the rightmost XFF is the safe append-only fallback.
func requestIdentity(r *http.Request) (ip, keyID, mask string) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	ip = "unknown"
	if peer != nil {
		ip = peer.String()
		if peer.IsLoopback() {
			candidate := strings.TrimSpace(r.Header.Get("X-Real-IP"))
			if candidate == "" {
				parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
				candidate = strings.TrimSpace(parts[len(parts)-1])
			}
			if parsed := net.ParseIP(candidate); parsed != nil {
				ip = parsed.String()
			}
		}
	}
	key := ""
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		key = parts[1]
	}
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("X-API-Key"))
	}
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("API-Key"))
	}
	if key == "" {
		return ip, "none", "none"
	}
	sum := sha256.Sum256([]byte(key))
	mask = "***"
	if len(key) > 6 {
		mask += key[len(key)-6:]
	}
	return ip, hex.EncodeToString(sum[:12]), mask
}

type trafficTotals struct {
	Requests    int64   `json:"requests"`
	Wire        int64   `json:"wire_bytes"`
	Before      int64   `json:"before_bytes"`
	After       int64   `json:"after_bytes"`
	Images      int64   `json:"images_removed"`
	Prompts     int64   `json:"prompts_appended"`
	PromptBytes int64   `json:"prompt_bytes"`
	Invalid     int64   `json:"invalid"`
	Canceled    int64   `json:"canceled"`
	FilterMS    float64 `json:"filter_ms"`
	MaxFilterMS float64 `json:"max_filter_ms"`
}

func (t *trafficTotals) add(r trafficRecord) {
	t.Requests++
	t.Wire += r.Wire
	t.Before += r.Before
	t.After += r.After
	t.Images += int64(r.Images)
	if r.Prompt {
		t.Prompts++
	}
	t.PromptBytes += r.PromptBytes
	t.FilterMS += r.FilterMS
	t.MaxFilterMS = max(t.MaxFilterMS, r.FilterMS)
	if !r.Valid {
		t.Invalid++
	}
	if r.Canceled {
		t.Canceled++
	}
}

type trafficGroup struct {
	IP      string `json:"ip"`
	KeyID   string `json:"key_id"`
	KeyMask string `json:"key_mask"`
	trafficTotals
}

type trafficSummary struct {
	From         string         `json:"from_day"`
	Through      string         `json:"through_day"`
	Scope        string         `json:"scope"`
	Total        trafficTotals  `json:"total"`
	Groups       []trafficGroup `json:"groups"`
	SkippedLines int            `json:"skipped_lines"`
}

func (s *trafficStore) summary(now time.Time, days int) (trafficSummary, error) {
	result := trafficSummary{From: now.In(trafficZone).AddDate(0, 0, 1-days).Format("2006-01-02"), Through: now.In(trafficZone).Format("2006-01-02"), Scope: "completed_image_cleaning_http_requests", Groups: []trafficGroup{}}
	groups := make(map[string]*trafficGroup)
	for i := days - 1; i >= 0; i-- {
		day := now.In(trafficZone).AddDate(0, 0, -i).Format("2006-01-02")
		// Capture a complete-line snapshot under the append lock, then release
		// it before reading so a long query never stalls inference logging.
		s.mu.Lock()
		f, err := os.Open(filepath.Join(s.dir, "traffic-"+day+".jsonl"))
		var size int64
		if err == nil {
			var info os.FileInfo
			info, err = f.Stat()
			if err == nil {
				size = info.Size()
			}
		}
		s.mu.Unlock()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			if f != nil {
				f.Close()
			}
			return result, err
		}
		scanner := bufio.NewScanner(io.NewSectionReader(f, 0, size))
		for scanner.Scan() {
			var r trafficRecord
			if json.Unmarshal(scanner.Bytes(), &r) != nil {
				result.SkippedLines++
				continue
			}
			key := r.IP + "/" + r.KeyID
			g := groups[key]
			if g == nil {
				// Cardinality is bounded per query rather than for the process.
				if len(groups) >= 10000 {
					f.Close()
					return result, fmt.Errorf("too many client groups; query fewer days")
				}
				g = &trafficGroup{IP: r.IP, KeyID: r.KeyID, KeyMask: r.KeyMask}
				groups[key] = g
			}
			g.add(r)
			result.Total.add(r)
		}
		err = scanner.Err()
		f.Close()
		if err != nil {
			return result, err
		}
	}
	for _, g := range groups {
		result.Groups = append(result.Groups, *g)
	}
	sort.Slice(result.Groups, func(i, j int) bool { return result.Groups[i].Wire > result.Groups[j].Wire })
	return result, nil
}

func (s *trafficStore) serve(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		http.Error(w, "Traffic statistics disabled", http.StatusServiceUnavailable)
		return
	}
	days := 1
	if v := r.URL.Query().Get("days"); v != "" {
		var err error
		days, err = strconv.Atoi(v)
		if err != nil || days < 1 || days > 7 {
			http.Error(w, "days must be between 1 and 7", http.StatusBadRequest)
			return
		}
	}
	result, err := s.summary(time.Now(), days)
	if err != nil {
		log.Printf("traffic_query_error type=%T", err)
		http.Error(w, "Traffic statistics unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(result)
}
