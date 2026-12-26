package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// runtimeConfig contains the settings that the administrator can change
// without rebuilding or restarting the relay.
type runtimeConfig struct {
	AppendPromptEnabled bool      `json:"append_prompt_enabled"`
	AppendPrompt        string    `json:"append_prompt"`
	MemoryMiB           int64     `json:"memory_mib"`
	ArchiveThreshold    int64     `json:"archive_threshold"`
	ArchiveMaxBytes     int64     `json:"archive_max_bytes"`
	ArchiveDays         int       `json:"archive_days"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type runtimeSettings struct {
	mu   sync.RWMutex
	path string
	data runtimeConfig
}

func newRuntimeSettings(path string, defaults runtimeConfig) (*runtimeSettings, error) {
	settings := &runtimeSettings{path: path, data: defaults}
	if path == "" {
		return settings, nil
	}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &settings.data); err != nil {
			return nil, err
		}
		if err := settings.validate(); err != nil {
			return nil, err
		}
		return settings, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := settings.saveLocked(); err != nil {
		return nil, err
	}
	return settings, nil
}

func (s *runtimeSettings) validate() error {
	if s.data.MemoryMiB < 1 || s.data.MemoryMiB > 64 ||
		s.data.ArchiveThreshold < 0 || s.data.ArchiveMaxBytes <= 0 ||
		s.data.ArchiveDays < 1 || s.data.ArchiveDays > 30 ||
		len([]byte(s.data.AppendPrompt)) > 16<<10 {
		return errors.New("invalid image ingress runtime configuration")
	}
	return nil
}

func (s *runtimeSettings) snapshot() runtimeConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data
}

func (s *runtimeSettings) update(next runtimeConfig) error {
	next.AppendPrompt = strings.TrimRight(next.AppendPrompt, "\r\n")
	next.UpdatedAt = time.Now().UTC()
	if next.ArchiveMaxBytes <= 0 {
		next.ArchiveMaxBytes = s.snapshot().ArchiveMaxBytes
	}
	if next.ArchiveThreshold < 0 {
		next.ArchiveThreshold = s.snapshot().ArchiveThreshold
	}
	if next.ArchiveDays <= 0 {
		next.ArchiveDays = s.snapshot().ArchiveDays
	}
	if err := validateRuntimeConfig(next); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.data
	s.data = next
	if err := s.saveLocked(); err != nil {
		s.data = previous
		return err
	}
	return nil
}

func validateRuntimeConfig(value runtimeConfig) error {
	if value.MemoryMiB < 1 || value.MemoryMiB > 64 ||
		value.ArchiveThreshold < 0 || value.ArchiveMaxBytes <= 0 ||
		value.ArchiveDays < 1 || value.ArchiveDays > 30 ||
		len([]byte(value.AppendPrompt)) > 16<<10 {
		return errors.New("invalid image ingress runtime configuration")
	}
	return nil
}

func (s *runtimeSettings) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
