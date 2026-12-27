package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"
)

const defaultMemoryLimit int64 = 10 << 20

// Build identity is embedded once and is identical on both deployment hosts.
var buildID = "development"

type counters struct{ active, requests, changed, images, before, after atomic.Int64 }

// Only conversation endpoints are decoded. Uploads, management and WebSocket
// traffic keep their original request bodies and headers.
func inferencePath(path string) bool {
	for _, suffix := range []string{"/responses", "/responses/compact", "/chat/completions", "/messages"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func decoder(source io.Reader, encoding string) (io.Reader, func(), error) {
	switch encoding {
	case "gzip":
		g, err := gzip.NewReader(source)
		if err != nil {
			return nil, nil, err
		}
		return g, func() { g.Close() }, nil
	case "zstd":
		z, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(128<<20))
		if err != nil {
			return nil, nil, err
		}
		return z, z.Close, nil
	default:
		return source, func() {}, nil
	}
}

type pumpResult struct {
	report streamReport
	err    error
}

// done publishes the immutable result before EOF/error reaches the transport.
// Closing a request on an early upstream response also aborts a stalled upload.
type requestPump struct {
	*io.PipeReader
	done     chan struct{}
	result   pumpResult
	original io.ReadCloser
	control  *http.ResponseController
	once     sync.Once
}

func (p *requestPump) Close() error {
	p.once.Do(func() {
		p.PipeReader.CloseWithError(context.Canceled)
		select {
		case <-p.done:
		default:
			// Unblock a source Read before closing the server request body.
			// net/http resets the deadline before reusing an HTTP/1 connection.
			p.control.SetReadDeadline(time.Now())
			p.original.Close()
		}
	})
	return nil
}

type pumpContextKey struct{}

func handler(target *url.URL, dir string, transport http.RoundTripper, stats *counters, archive *bodyArchive) http.Handler {
	return handlerWithMemory(target, dir, transport, stats, archive, defaultMemoryLimit)
}

func handlerWithMemory(target *url.URL, dir string, transport http.RoundTripper, stats *counters, archive *bodyArchive, memoryLimit int64) http.Handler {
	return handlerWithTraffic(target, dir, transport, stats, archive, memoryLimit, nil)
}

func handlerWithTraffic(target *url.URL, dir string, transport http.RoundTripper, stats *counters, archive *bodyArchive, memoryLimit int64, traffic *trafficStore) http.Handler {
	settings := &runtimeSettings{data: runtimeConfig{
		MemoryMiB:        max(int64(1), memoryLimit/(1<<20)),
		ArchiveThreshold: 10_000_000,
		ArchiveMaxBytes:  1_000_000_000,
		ArchiveDays:      7,
	}}
	return handlerWithRuntime(target, dir, transport, stats, archive, settings, traffic)
}

func handlerWithRuntime(target *url.URL, dir string, transport http.RoundTripper, stats *counters, archive *bodyArchive, settings *runtimeSettings, traffic *trafficStore) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: transport, FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Host = p.In.Host
			// Preserve Caddy's sanitized client identity; do not substitute loopback.
			for _, key := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host"} {
				if v := p.In.Header.Values(key); len(v) != 0 {
					p.Out.Header[key] = append([]string(nil), v...)
				}
			}
		},
		ModifyResponse: func(response *http.Response) error {
			if record, ok := response.Request.Context().Value(trafficContextKey{}).(*trafficRecord); ok {
				record.Status = response.StatusCode
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			status := http.StatusBadGateway
			if pump, ok := r.Context().Value(pumpContextKey{}).(*requestPump); ok {
				select {
				case <-pump.done:
					if pump.result.err != nil {
						status = http.StatusBadRequest
					}
				default:
				}
			}
			log.Printf("transport_error type=%T canceled=%t status=%d", err, r.Context().Err() != nil, status)
			if record, ok := r.Context().Value(trafficContextKey{}).(*trafficRecord); ok {
				record.Status = status
			}
			if r.Context().Err() == nil {
				http.Error(w, "Request stream failed", status)
			}
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_image_ingress_control/") {
			serveControl(w, r, settings, stats, traffic, archive)
			return
		}
		if r.URL.Path == "/_image_ingress_health" || r.URL.Path == "/_cpa_image_health" || r.URL.Path == "/_image_ingress_stats" {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/_image_ingress_stats" {
				traffic.serve(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			runtime := settings.snapshot()
			json.NewEncoder(w).Encode(map[string]any{
				"build": buildID, "archive_enabled": archive != nil,
				"traffic_stats_enabled": traffic != nil,
				"ok":                    true, "model": "all", "policy": imagePolicy,
				"current_tool_image_limit": currentToolImageLimit,
				"streaming":                true, "memory_threshold_bytes": runtime.MemoryMiB << 20,
				"active": stats.active.Load(), "requests": stats.requests.Load(),
				"rewritten": stats.changed.Load(), "images_removed": stats.images.Load(),
				"before_bytes": stats.before.Load(), "after_bytes": stats.after.Load(),
			})
			return
		}
		encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
		if r.Method != http.MethodPost || !inferencePath(r.URL.Path) || r.Header.Get("Upgrade") != "" || r.Body == nil ||
			(encoding != "" && encoding != "identity" && encoding != "gzip" && encoding != "zstd") {
			proxy.ServeHTTP(w, r)
			return
		}
		runtime := settings.snapshot()
		stats.requests.Add(1)
		stats.active.Add(1)
		defer stats.active.Add(-1)
		started := time.Now()
		ip, keyID, keyMask := requestIdentity(r)
		record := &trafficRecord{Started: started.UTC(), IP: ip, KeyID: keyID, KeyMask: keyMask, Path: r.URL.Path, Encoding: encoding}
		if record.Encoding == "" {
			record.Encoding = "identity"
		}
		r = r.WithContext(context.WithValue(r.Context(), trafficContextKey{}, record))
		defer func() {
			record.Finished = time.Now().UTC()
			record.TotalMS = milliseconds(time.Since(started))
			record.Canceled = r.Context().Err() != nil
			if traffic != nil {
				if err := traffic.append(*record); err != nil {
					log.Printf("traffic_write_error type=%T", err)
				}
			}
		}()
		// Body size is unbounded; pending blocks still obey the memory budget.
		original := r.Body
		defer original.Close()
		inputTiming := &timedReader{reader: original}
		wire := &observedReader{reader: inputTiming}
		filterStarted := time.Now()
		source, closeDecoder, err := decoder(wire, encoding)
		if err != nil {
			record.Status = http.StatusBadRequest
			record.Wire = wire.bytes
			record.ReadWaitMS = milliseconds(inputTiming.wait)
			record.FilterMS = milliseconds(max(time.Duration(0), time.Since(filterStarted)-inputTiming.wait))
			http.Error(w, "Invalid compressed request header", http.StatusBadRequest)
			return
		}
		reader, writer := io.Pipe()
		outputTiming := &timedWriter{writer: writer}
		control := http.NewResponseController(w)
		// Early authorization failures must not wait for the client's whole upload.
		control.EnableFullDuplex()
		pump := &requestPump{PipeReader: reader, done: make(chan struct{}), original: original, control: control}
		go func() {
			report, err := transformWithPrompt(source, outputTiming, dir, runtime.MemoryMiB<<20, archive, r.URL.Path, func() string {
				if runtime.AppendPromptEnabled {
					return runtime.AppendPrompt
				}
				return ""
			}())
			closeDecoder()
			// This estimate includes decoder/parser/storage work and scheduling,
			// but excludes blocking input reads, pipe writes and response waiting.
			record.FilterMS = milliseconds(max(time.Duration(0), time.Since(filterStarted)-inputTiming.wait-outputTiming.wait))
			record.ReadWaitMS = milliseconds(inputTiming.wait)
			record.WriteWaitMS = milliseconds(outputTiming.wait)
			if err != nil && wire.err != nil {
				err = wire.err
			}
			pump.result = pumpResult{report: report, err: err}
			close(pump.done)
			// A failed JSON/decompression stream never sends a normal request EOF.
			writer.CloseWithError(err)
		}()
		defer func() {
			pump.Close()
			<-pump.done
			report := pump.result.report
			record.Wire, record.Before, record.After = wire.bytes, report.before, report.after
			record.Images, record.Valid = report.replaced, pump.result.err == nil
			record.Prompt, record.PromptBytes = report.promptAppended, report.promptBytes
			stats.before.Add(report.before)
			stats.after.Add(report.after)
			if report.replaced > 0 || report.promptAppended {
				stats.changed.Add(1)
				stats.images.Add(int64(report.replaced))
			}
			log.Printf("stream_done ip=%s key_id=%s key_mask=%q removed=%d prompt_appended=%t prompt_bytes=%d before=%d after=%d wire_bytes=%d memory_buffer_peak=%d moved_bytes=%d copied_bytes=%d disk_bytes=%d spill_files=%d encoding=%s elapsed_ms=%d filter_ms=%.3f read_wait_ms=%.3f write_wait_ms=%.3f valid=%t canceled=%t",
				record.IP, record.KeyID, record.KeyMask, report.replaced, report.promptAppended, report.promptBytes, report.before, report.after, wire.bytes, report.memoryPeak, report.movedBytes, report.copiedBytes, report.diskBytes, report.spillFiles, encoding, time.Since(started).Milliseconds(), record.FilterMS, record.ReadWaitMS, record.WriteWaitMS, pump.result.err == nil, r.Context().Err() != nil)
			if report.archiveErr != nil {
				log.Printf("archive_error type=%T after=%d", report.archiveErr, report.after)
			} else if report.archiveName != "" {
				log.Printf("body_archived file=%s before=%d after=%d removed=%d", report.archiveName, report.before, report.after, report.replaced)
			}
		}()
		r.Body = pump
		r.ContentLength = -1
		r.GetBody = nil
		r.TransferEncoding = nil
		// The output is decoded JSON with an unknown final length. Clearing
		// integrity headers is required even if no history images are found.
		for _, key := range []string{"Content-Encoding", "Content-Length", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest"} {
			r.Header.Del(key)
		}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), pumpContextKey{}, pump)))
	})
}

func main() {
	listen := flag.String("listen", "127.0.0.1:18319", "loopback listen address")
	upstream := flag.String("upstream", "http://127.0.0.1:8080", "local API origin")
	dir := flag.String("spool-dir", "/var/lib/request-image-ingress/tmp", "data disk spill directory")
	memoryMiB := flag.Int64("memory-mib", 10, "shared per-request body buffer threshold")
	statsDir := flag.String("stats-dir", "", "private seven-day request metadata directory; empty disables persistence")
	archiveDir := flag.String("archive-dir", "", "private post-rewrite body archive; empty disables recording")
	archiveThreshold := flag.Int64("archive-threshold", 10_000_000, "save bodies strictly larger than this many decoded bytes")
	archiveMaxBytes := flag.Int64("archive-max-bytes", 1_000_000_000, "maximum retained archive bytes")
	archiveDays := flag.Int("archive-days", 7, "archive retention in days")
	runtimeConfigPath := flag.String("runtime-config", "/var/lib/sub2-image-ingress/runtime.json", "mutable runtime configuration file")
	flag.Parse()
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		log.Fatal("listen must be loopback")
	}
	target, err := url.Parse(*upstream)
	if err != nil || target.Scheme != "http" || net.ParseIP(target.Hostname()) == nil || !net.ParseIP(target.Hostname()).IsLoopback() {
		log.Fatal("upstream must be local HTTP")
	}
	if *memoryMiB < 1 || *memoryMiB > 64 || *archiveThreshold < 0 || *archiveMaxBytes <= 0 || *archiveDays < 1 {
		log.Fatal("invalid memory or archive limits")
	}
	settings, err := newRuntimeSettings(*runtimeConfigPath, runtimeConfig{
		MemoryMiB: *memoryMiB, ArchiveThreshold: *archiveThreshold,
		ArchiveMaxBytes: *archiveMaxBytes, ArchiveDays: *archiveDays,
	})
	if err != nil {
		log.Fatal(err)
	}
	runtime := settings.snapshot()
	for _, path := range []string{*dir, *archiveDir} {
		if path == "" {
			continue
		}
		if err = os.MkdirAll(path, 0700); err != nil {
			log.Fatal(err)
		}
		if err = os.Chmod(path, 0700); err != nil {
			log.Fatal(err)
		}
	}
	// Both hosts run the same binary; only the diagnostic archive is optional.
	var archive *bodyArchive
	if *archiveDir != "" {
		archive = &bodyArchive{dir: *archiveDir, threshold: *archiveThreshold, maxBytes: *archiveMaxBytes, maxAge: time.Duration(*archiveDays) * 24 * time.Hour}
		if err = archive.cleanup(time.Now()); err != nil {
			log.Fatal(err)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 32
	traffic, err := newTrafficStore(*statsDir)
	if err != nil {
		log.Fatal(err)
	}
	defer traffic.close()
	stats := &counters{}
	s := &http.Server{Addr: *listen, Handler: handlerWithRuntime(target, *dir, transport, stats, archive, settings, traffic), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 90 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				if archive == nil {
					continue
				}
				if err := archive.cleanup(now); err != nil {
					log.Printf("archive_cleanup_error type=%T", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		s.Shutdown(c)
		close(done)
	}()
	log.Printf("started listen=%s model=all streaming=true memory_mib=%d policy=%s", *listen, runtime.MemoryMiB, imagePolicy)
	log.Printf("archive enabled=%t threshold=%d max_bytes=%d days=%d", archive != nil, *archiveThreshold, *archiveMaxBytes, *archiveDays)
	if err = s.ListenAndServe(); errors.Is(err, http.ErrServerClosed) {
		<-done
	} else if err != nil {
		log.Fatal(err)
	}
}
