package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	candy "github.com/zhongshen6/sub2api-intelligence/internal/candyeval"
)

// Exercise the real management adapter, including deduplication and OAuth filtering.
func automaticFixture(t *testing.T, now time.Time) (*sub2Bridge, *[]string) {
	t.Helper()
	disabled := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "private" {
			t.Error("missing management authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		var data any
		switch {
		case r.URL.Path == "/api/v1/admin/usage":
			if r.URL.Query().Get("sort_order") != "desc" || r.URL.Query().Get("timezone") != "UTC" {
				t.Error("usage query lost ordering or timezone")
			}
			rows := []map[string]any{}
			for _, id := range []int{1, 1, 2, 3, 4, 5, 6} {
				rows = append(rows, map[string]any{"account_id": id, "created_at": now.Add(-time.Minute)})
			}
			rows = append(rows, map[string]any{"account_id": 7, "created_at": now.Add(-8 * time.Minute)})
			data = map[string]any{"items": rows}
		case r.URL.Path == "/api/v1/admin/intelligence/accounts":
			accounts := []map[string]any{}
			for id := 1; id <= 7; id++ {
				provider := "codex"
				if id == 3 {
					provider = "openai"
				}
				accounts = append(accounts, map[string]any{"id": strconv.Itoa(id), "name": fmt.Sprint("account", id), "provider": provider, "disabled": id == 4, "unavailable": id == 5})
			}
			data = accounts
		case strings.HasSuffix(r.URL.Path, "/schedulable"):
			id := strings.Split(r.URL.Path, "/")[5]
			var body map[string]bool
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["schedulable"] {
				t.Error("must only disable scheduling")
			}
			disabled = append(disabled, id)
			data = map[string]any{}
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/")
			kind := "oauth"
			if id == "6" {
				kind = "setup-token"
			}
			data = map[string]any{"platform": "openai", "type": kind, "status": "active", "schedulable": true}
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(server.Close)
	return &sub2Bridge{baseURL: server.URL, adminKey: "private", client: server.Client()}, &disabled
}

func TestAutomaticAudioRecentAccountsAndDefiniteFailure(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 2, 0, 0, time.UTC)
	bridge, disabled := automaticFixture(t, now)
	accounts, err := bridge.recentAudioAccounts(context.Background(), now)
	if err != nil || len(accounts) != 2 || accounts[0].ID != "1" || accounts[1].ID != "2" {
		t.Fatalf("recent OAuth candidates: %+v %v", accounts, err)
	}
	s, err := newAutoAudio(filepath.Join(t.TempDir(), "auto.json"), bridge)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := s.dispatch("POST", []byte(`{"enabled":true}`)); status != 200 {
		t.Fatal("enable failed")
	}
	checked := map[string]int{}
	s.check = func(_ context.Context, account candy.NativeCredential, model string) (candy.AudioCheckResult, error) {
		checked[account.ID]++
		if model != autoAudioModel {
			t.Error("wrong test model")
		}
		if account.ID == "1" {
			return candy.AudioCheckResult{Status: "wrong", DefiniteFailure: true, RecordID: "failed-record"}, nil
		}
		return candy.AudioCheckResult{Status: "failed", Error: "HTTP 503"}, nil
	}
	s.run(context.Background(), now)
	if len(checked) != 2 || checked["1"] != 1 || checked["2"] != 1 || len(*disabled) != 1 || (*disabled)[0] != "1" {
		t.Fatalf("selection or disable rule incorrect: %v %v", checked, *disabled)
	}
	reloaded, err := newAutoAudio(s.path, bridge)
	if err != nil || !reloaded.state.Enabled || len(reloaded.state.Entries) != 2 || reloaded.next.IsZero() {
		t.Fatalf("state not persisted: %+v %v", reloaded, err)
	}
}

func TestAutomaticAudioDisableDuringCheckStopsMutations(t *testing.T) {
	now := time.Now()
	bridge, disabled := automaticFixture(t, now)
	s, err := newAutoAudio(filepath.Join(t.TempDir(), "auto.json"), bridge)
	if err != nil {
		t.Fatal(err)
	}
	s.state.Enabled = true
	s.check = func(_ context.Context, _ candy.NativeCredential, _ string) (candy.AudioCheckResult, error) {
		status, _ := s.dispatch("POST", []byte(`{"enabled":false}`))
		if status != 200 {
			t.Error("disable failed")
		}
		return candy.AudioCheckResult{Status: "wrong", DefiniteFailure: true}, nil
	}
	s.run(context.Background(), now)
	if len(*disabled) != 0 {
		t.Fatal("account disabled after scheduler switched off")
	}
	if status, _ := s.dispatch("POST", []byte(`{}`)); status != 400 {
		t.Fatal("missing boolean accepted")
	}
}

func TestAutomaticAudioAdminSessionRequired(t *testing.T) {
	app, _ := testApp(t)
	auto, err := newAutoAudio(filepath.Join(t.TempDir(), "auto.json"), app.bridge)
	if err != nil {
		t.Fatal(err)
	}
	app.automatic = auto
	body := `{"method":"POST","path":"` + autoAudioAPI + `","body":{"enabled":true}}`
	request := httptest.NewRequest("POST", "/intelligence/api/dispatch", strings.NewReader(body))
	request.Header.Set("Origin", app.cfg.PublicOrigin)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, request)
	if w.Code != 401 || auto.state.Enabled {
		t.Fatal("unauthenticated scheduler change")
	}
	app.sessions["session"] = loginSession{token: "admin", expires: time.Now().Add(time.Hour)}
	request = httptest.NewRequest("POST", "/intelligence/api/dispatch", strings.NewReader(body))
	request.Header.Set("Origin", app.cfg.PublicOrigin)
	request.AddCookie(&http.Cookie{Name: "sub2_intelligence", Value: "session"})
	w = httptest.NewRecorder()
	app.ServeHTTP(w, request)
	if w.Code != 200 || !auto.state.Enabled {
		t.Fatalf("admin scheduler change failed: %d %s", w.Code, w.Body.String())
	}
}
