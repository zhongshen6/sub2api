package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Only completed, post-rewrite bodies are retained. HTTP headers are never
// archived, and filenames contain only time and an independently random suffix.
type bodyArchive struct {
	mu                  sync.Mutex
	dir                 string
	threshold, maxBytes int64
	maxAge              time.Duration
	active              map[string]bool
}

type archiveEntry struct {
	path     string
	size     int64
	modified time.Time
}

func (a *bodyArchive) prune(now time.Time, reserve int64) error {
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return err
	}
	var files []archiveEntry
	var total int64
	for _, entry := range entries {
		// A previous crash may leave an unpublished file. The archive mutex
		// guarantees that no active writer owns a pending file during pruning.
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), ".pending-") {
			if a.active[filepath.Join(a.dir, entry.Name())] {
				continue
			}
			if err = os.Remove(filepath.Join(a.dir, entry.Name())); err != nil {
				return err
			}
			continue
		}
		// Ignore unrelated files and symlinks; retention owns only this prefix.
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), "body-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		path := filepath.Join(a.dir, entry.Name())
		if now.Sub(info.ModTime()) > a.maxAge {
			if err = os.Remove(path); err != nil {
				return err
			}
			continue
		}
		files = append(files, archiveEntry{path, info.Size(), info.ModTime()})
		total += info.Size()
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modified.Before(files[j].modified) })
	for _, f := range files {
		if total+reserve <= a.maxBytes {
			break
		}
		if err = os.Remove(f.path); err != nil {
			return err
		}
		total -= f.size
	}
	return nil
}

// Register active recordings so periodic retention cannot remove their files.
// The archive lock protects ownership, not the duration of a slow upload.
func (a *bodyArchive) begin() (*os.File, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.CreateTemp(a.dir, ".pending-*")
	if err != nil {
		return nil, err
	}
	if a.active == nil {
		a.active = make(map[string]bool)
	}
	a.active[f.Name()] = true
	return f, nil
}

func (a *bodyArchive) abort(f *os.File) {
	if f == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f.Close()
	os.Remove(f.Name())
	delete(a.active, f.Name())
}

// Only a validated, completed stream is published as a diagnostic sample.
// Partial JSON and bad compression checksums never become visible body files.
func (a *bodyArchive) publish(f *os.File, report imageReport) (name string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tmp := f.Name()
	defer func() { f.Close(); os.Remove(tmp); delete(a.active, tmp) }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() != report.after || report.after <= a.threshold || report.after > a.maxBytes {
		return "", fmt.Errorf("archive size mismatch or budget exceeded")
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	if err = a.prune(time.Now(), report.after); err != nil {
		return "", err
	}
	name = "body-" + time.Now().UTC().Format("20060102T150405.000000Z") + "-" + strings.TrimPrefix(filepath.Base(tmp), ".pending-") + ".json"
	// Rename publishes a complete file; partial writes are never valid samples.
	if err = os.Rename(tmp, filepath.Join(a.dir, name)); err != nil {
		return "", err
	}
	return name, nil
}

// Periodic cleanup enforces age retention even when large requests stop.
func (a *bodyArchive) cleanup(now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prune(now, 0)
}
