package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Test the external boundary against a real HTTP server rather than mocking the
// evaluator callback, including login roles, routing and account-bound payloads.
func testApp(t *testing.T) (*application, *int) {
	t.Helper()
	changes := new(int)
	sub2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/auth/me" {
			switch r.Header.Get("Authorization") {
			case "Bearer admin":
				w.Write([]byte(`{"code":0,"data":{"role":"admin"}}`))
			case "Bearer user":
				w.Write([]byte(`{"code":0,"data":{"role":"user"}}`))
			default:
				w.WriteHeader(401)
				w.Write([]byte(`{"code":401,"message":"Expired"}`))
			}
			return
		}
		if r.Header.Get("X-API-Key") != "server-only-key" {
			t.Error("server key missing")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v1/admin/intelligence/accounts":
			w.Write([]byte(`{"code":0,"data":[{"id":"7","provider":"codex","codex_protocol":true}]}`))
		case "/api/v1/admin/intelligence/execute":
			var request struct {
				AccountID string          `json:"account_id"`
				Body      json.RawMessage `json:"body"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.AccountID != "7" || !bytes.Contains(request.Body, []byte(`"audio_url":"data:audio/wav;base64,UklGRg=="`)) {
				t.Error("pinned audio payload lost")
			}
			json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"status_code": 400, "body": []byte("unsupported audio"), "error": "HTTP 400: unsupported audio"}})
		case "/api/v1/admin/accounts/7/schedulable":
			*changes++
			w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			t.Errorf("unexpected Sub2 route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(sub2.Close)
	return &application{
		cfg:      config{MountPath: "/intelligence/", PublicOrigin: "https://sub2.test"},
		bridge:   &sub2Bridge{baseURL: sub2.URL, adminKey: "server-only-key", client: sub2.Client()},
		sessions: make(map[string]loginSession),
	}, changes
}

func TestAdministratorSessionAndDispatch(t *testing.T) {
	app, changes := testApp(t)
	request := func(path, body, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/intelligence/"+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w
	}
	for _, token := range []string{"user", "expired"} {
		w := request("api/session", `{"token":"`+token+`"}`, "https://sub2.test", nil)
		if w.Code != 401 && w.Code != 403 {
			t.Fatalf("non-admin admitted: %d %s", w.Code, w.Body.String())
		}
	}
	if w := request("api/session", `{"token":"admin"}`, "https://other.test", nil); w.Code != 403 {
		t.Fatal("cross-origin login accepted")
	}
	w := request("api/session", `{"token":"admin"}`, "https://sub2.test", nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("admin login: %d %s", w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || strings.Contains(cookie.Value, "admin") {
		t.Fatal("unsafe session cookie")
	}
	body := `{"method":"PATCH","path":"/v0/management/auth-files/status","body":{"name":"7","disabled":true}}`
	if w := request("api/dispatch", body, "https://sub2.test", nil); w.Code != 401 {
		t.Fatal("unauthenticated mutation accepted")
	}
	if w := request("api/dispatch", body, "https://sub2.test", cookie); w.Code != 200 || *changes != 1 {
		t.Fatalf("account switch: %d %s", w.Code, w.Body.String())
	}
	for id := range app.sessions {
		app.sessions[id] = loginSession{token: "user", expires: time.Now().Add(time.Hour)}
	}
	if w := request("api/dispatch", body, "https://sub2.test", cookie); w.Code != 403 || *changes != 1 {
		t.Fatal("demoted administrator retained access")
	}
}

func TestExternalAudioUsesPinnedGatewayAndPreservesFailure(t *testing.T) {
	app, _ := testApp(t)
	body := []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}]}`)
	result, err := app.bridge.execute(context.Background(), "7", "gpt-6.3-astra", body, http.Header{})
	if err == nil || result.StatusCode != 400 || string(result.Body) != "unsupported audio" {
		t.Fatalf("upstream failure lost: %+v %v", result, err)
	}
	public, err := adaptAudio(body, false)
	if err != nil || !bytes.Equal(public, body) {
		t.Fatal("public API audio was changed")
	}
}
