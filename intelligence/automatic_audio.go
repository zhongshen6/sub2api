package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	candy "github.com/zhongshen6/sub2api-intelligence/internal/candyeval"
)

const autoAudioInterval = 7 * time.Minute
const autoAudioModel = "gpt-6.3-astra"
const autoAudioAPI = "/v0/management/plugins/cpa-codex-candy-eval/automatic-audio"

type autoAudioEntry struct {
	At        time.Time              `json:"at"`
	AccountID string                 `json:"account_id"`
	Name      string                 `json:"name"`
	Result    candy.AudioCheckResult `json:"result"`
	Action    string                 `json:"action"`
	Error     string                 `json:"error,omitempty"`
}

// Persist only the switch and bounded outcomes, not usage pages or account secrets.
type autoAudioState struct {
	Enabled    bool             `json:"enabled"`
	LastRun    time.Time        `json:"last_run,omitempty"`
	LastError  string           `json:"last_error,omitempty"`
	Candidates int              `json:"candidates"`
	Entries    []autoAudioEntry `json:"entries"`
}

type autoAudioService struct {
	mu      sync.Mutex
	path    string
	state   autoAudioState
	next    time.Time
	active  bool
	cancel  context.CancelFunc
	bridge  *sub2Bridge
	check   func(context.Context, candy.NativeCredential, string) (candy.AudioCheckResult, error)
	workers sync.WaitGroup
}

func newAutoAudio(path string, bridge *sub2Bridge) (*autoAudioService, error) {
	s := &autoAudioService{path: path, bridge: bridge, check: candy.RunAutomaticAudio}
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &s.state); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// A restart never immediately disables accounts based on an old pending batch.
	if s.state.Enabled {
		s.next = time.Now().Add(autoAudioInterval)
	}
	if len(s.state.Entries) > 40 {
		s.state.Entries = append([]autoAudioEntry(nil), s.state.Entries[len(s.state.Entries)-40:]...)
	}
	return s, nil
}

func (s *autoAudioService) saveLocked() error {
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	// Settings and history change together through an atomic file replacement.
	defer os.Remove(tmp)
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *autoAudioService) snapshot() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	state.Entries = append([]autoAudioEntry(nil), s.state.Entries...)
	// Entries are immutable; appending/trimming never edits existing outcomes.
	return struct {
		autoAudioState
		Next            time.Time `json:"next_run,omitempty"`
		Running         bool      `json:"running"`
		IntervalSeconds int       `json:"interval_seconds"`
		SampleSize      int       `json:"sample_size"`
		Model           string    `json:"model"`
	}{state, s.next, s.active, 420, 2, autoAudioModel}
}

func (s *autoAudioService) dispatch(method string, body []byte) (int, []byte) {
	if method == http.MethodPost {
		var request struct {
			Enabled *bool `json:"enabled"`
		}
		if json.Unmarshal(body, &request) != nil || request.Enabled == nil {
			return apiError(400, "启用状态无效")
		}
		s.mu.Lock()
		// Only successful durable writes change the effective enabled state.
		previous := s.state.Enabled
		s.state.Enabled = *request.Enabled
		if err := s.saveLocked(); err != nil {
			s.state.Enabled = previous
			s.mu.Unlock()
			return apiError(500, "自动检查设置保存失败")
		}
		if !s.state.Enabled {
			s.next = time.Time{}
			if s.cancel != nil {
				s.cancel()
			}
		} else if !previous {
			s.next = time.Now().Add(autoAudioInterval)
		}
		s.mu.Unlock()
	} else if method != http.MethodGet {
		return apiError(405, "不支持的操作")
	}
	data, _ := json.Marshal(s.snapshot())
	return 200, data
}

func (s *autoAudioService) loop(ctx context.Context) {
	// Keep one in-flight batch; missed ticks never accumulate a test backlog.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			if s.cancel != nil {
				s.cancel()
			}
			s.mu.Unlock()
			s.workers.Wait()
			return
		case now := <-ticker.C:
			s.mu.Lock()
			if !s.state.Enabled || s.active || now.Before(s.next) {
				s.mu.Unlock()
				continue
			}
			child, cancel := context.WithTimeout(ctx, 6*time.Minute)
			s.active = true
			s.cancel = cancel
			s.next = now.Add(autoAudioInterval)
			s.workers.Add(1)
			s.mu.Unlock()
			go func() {
				defer s.workers.Done()
				// The batch remains cancelable while the administrator turns it off.
				defer cancel()
				s.run(child, now)
				s.mu.Lock()
				s.active = false
				s.cancel = nil
				s.mu.Unlock()
			}()
		}
	}
}

func (s *autoAudioService) run(ctx context.Context, now time.Time) {
	// A usage-query failure ends the cycle without selecting or disabling accounts.
	accounts, err := s.bridge.recentAudioAccounts(ctx, now)
	s.mu.Lock()
	s.state.LastRun = now
	s.state.LastError = ""
	s.state.Candidates = len(accounts)
	if err != nil {
		s.state.LastError = err.Error()
	}
	if saveErr := s.saveLocked(); saveErr != nil {
		s.state.LastError = "自动检查记录保存失败：" + saveErr.Error()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if err != nil {
		return
	}
	// Select without replacement. Account checks below are sequential and pinned.
	for i := len(accounts) - 1; i > 0; i-- {
		n, e := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if e != nil {
			return
		}
		j := int(n.Int64())
		accounts[i], accounts[j] = accounts[j], accounts[i]
	}
	for _, account := range accounts[:min(2, len(accounts))] {
		if ctx.Err() != nil {
			return
		}
		entry := autoAudioEntry{At: time.Now(), AccountID: account.ID, Name: account.Name, Action: "unchanged"}
		// Check live eligibility immediately before sampling and before disabling.
		if err = s.bridge.checkAudioAccount(ctx, account.ID); err != nil {
			entry.Action = "skipped"
			entry.Error = err.Error()
			s.append(entry)
			continue
		}
		entry.Result, err = s.check(ctx, account, autoAudioModel)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			entry.Action = "error"
			entry.Error = err.Error()
		} else if entry.Result.DefiniteFailure {
			s.mu.Lock()
			// Serialize the switch with disabling this scheduler in the administrator UI.
			if s.state.Enabled && ctx.Err() == nil {
				err = s.bridge.checkAudioAccount(ctx, account.ID)
				if err == nil {
					err = s.bridge.call(ctx, http.MethodPost, "/api/v1/admin/accounts/"+account.ID+"/schedulable", "", map[string]bool{"schedulable": false}, nil)
				}
				if err == nil {
					entry.Action = "disabled"
				} else {
					entry.Action = "error"
					entry.Error = err.Error()
				}
			}
			s.mu.Unlock()
		} else if entry.Result.Status == "correct" {
			entry.Action = "passed"
		} else {
			entry.Action = "inconclusive"
		}
		s.append(entry)
	}
}

func (s *autoAudioService) append(entry autoAudioEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Entries = append(s.state.Entries, entry)
	// Keep the settings page bounded even after months of automatic checks.
	if len(s.state.Entries) > 40 {
		s.state.Entries = append([]autoAudioEntry(nil), s.state.Entries[len(s.state.Entries)-40:]...)
	}
	if err := s.saveLocked(); err != nil {
		s.state.LastError = "自动检查记录保存失败：" + err.Error()
	}
}

func (b *sub2Bridge) checkAudioAccount(ctx context.Context, id string) error {
	// Setup tokens and API-key accounts are deliberately outside this policy.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var account struct {
		Platform, Type, Status string
		Schedulable            bool
	}
	if err := b.call(ctx, http.MethodGet, "/api/v1/admin/accounts/"+id, "", nil, &account); err != nil {
		return err
	}
	if account.Platform != "openai" || account.Type != "oauth" || account.Status != "active" || !account.Schedulable {
		return fmt.Errorf("账号不再是可调度的GPT OAuth账号")
	}
	return nil
}

// Usage pages are descending. Filter timestamps locally because Sub2 accepts dates only.
func (b *sub2Bridge) recentAudioAccounts(ctx context.Context, now time.Time) ([]candy.NativeCredential, error) {
	since := now.Add(-autoAudioInterval)
	ids := map[int64]bool{}
	finished := false
	for page := 1; page <= 100; page++ {
		// UTC dates cover midnight, while timestamps enforce the exact seven minutes.
		query := url.Values{"start_date": {since.UTC().Format("2006-01-02")}, "end_date": {now.UTC().Format("2006-01-02")}, "timezone": {"UTC"}, "page_size": {"100"}, "page": {strconv.Itoa(page)}, "sort_by": {"created_at"}, "sort_order": {"desc"}}
		var result struct {
			Items []struct {
				AccountID int64     `json:"account_id"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"items"`
		}
		if err := b.call(ctx, http.MethodGet, "/api/v1/admin/usage?"+query.Encode(), "", nil, &result); err != nil {
			return nil, err
		}
		for _, row := range result.Items {
			if row.CreatedAt.IsZero() {
				return nil, fmt.Errorf("使用记录缺少时间，停止本轮检查")
			}
			if row.CreatedAt.Before(since) {
				finished = true
				continue
			}
			if !row.CreatedAt.After(now) && row.AccountID > 0 {
				// Heavy callers still receive one chance in the random account sample.
				ids[row.AccountID] = true
			}
		}
		if finished || len(result.Items) < 100 {
			finished = true
			break
		}
	}
	if !finished {
		return nil, fmt.Errorf("近期使用记录过多，停止本轮检查")
	}
	accounts, err := b.accounts()
	if err != nil {
		return nil, err
	}
	selected := []candy.NativeCredential{}
	for _, account := range accounts {
		id, err := strconv.ParseInt(account.ID, 10, 64)
		if err != nil || !ids[id] || account.Disabled || account.Unavailable || account.Provider != "codex" {
			continue
		}
		// Inventory's codex label includes other credential types; verify actual OAuth.
		if err = b.checkAudioAccount(ctx, account.ID); err == nil {
			selected = append(selected, account)
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	return selected, nil
}
