package main

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// controlRequestAllowed keeps the management API off the public reverse
// proxy. The intelligence page reaches it through the local loopback hop.
func controlRequestAllowed(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() &&
		r.Header.Get("X-Forwarded-For") == "" &&
		r.Header.Get("X-Real-IP") == ""
}

func serveControl(w http.ResponseWriter, r *http.Request, settings *runtimeSettings, stats *counters, traffic *trafficStore, archive *bodyArchive) {
	if !controlRequestAllowed(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case "/_image_ingress_control/config":
		if r.Method == http.MethodGet {
			json.NewEncoder(w).Encode(settings.snapshot())
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var next runtimeConfig
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			http.Error(w, "invalid configuration", http.StatusBadRequest)
			return
		}
		current := settings.snapshot()
		next.ArchiveThreshold = current.ArchiveThreshold
		next.ArchiveMaxBytes = current.ArchiveMaxBytes
		next.ArchiveDays = current.ArchiveDays
		if err := settings.update(next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(settings.snapshot())
	case "/_image_ingress_control/health":
		runtime := settings.snapshot()
		json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "build": buildID, "policy": imagePolicy,
			"current_tool_image_limit": currentToolImageLimit,
			"append_prompt_enabled":    runtime.AppendPromptEnabled,
			"append_prompt_configured": runtime.AppendPrompt != "",
			"memory_mib":               runtime.MemoryMiB,
			"active":                   stats.active.Load(), "requests": stats.requests.Load(),
			"rewritten": stats.changed.Load(), "images_removed": stats.images.Load(),
			"before_bytes": stats.before.Load(), "after_bytes": stats.after.Load(),
			"archive_enabled": archive != nil,
		})
	case "/_image_ingress_control/stats":
		if traffic == nil {
			http.Error(w, "traffic statistics disabled", http.StatusServiceUnavailable)
			return
		}
		days, err := strconv.Atoi(r.URL.Query().Get("days"))
		if r.URL.Query().Get("days") == "" {
			days = 1
		}
		if err != nil || days < 1 || days > 7 {
			http.Error(w, "days must be between 1 and 7", http.StatusBadRequest)
			return
		}
		summary, err := traffic.summary(time.Now(), days)
		if err != nil {
			http.Error(w, "traffic statistics unavailable", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(summary)
	default:
		if strings.HasPrefix(r.URL.Path, "/_image_ingress_control/") {
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
	}
}
