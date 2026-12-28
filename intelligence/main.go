package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	candy "github.com/zhongshen6/sub2api-intelligence/internal/candyeval"
)

type config struct {
	Listen          string `json:"listen"`
	Sub2URL         string `json:"sub2_url"`
	AdminKey        string `json:"admin_key"`
	ImageIngressURL string `json:"image_ingress_url"`
	PublicOrigin    string `json:"public_origin"`
	MountPath       string `json:"mount_path"`
	StateFile       string `json:"state_file"`
}

type loginSession struct {
	token   string
	expires time.Time
}
type application struct {
	cfg       config
	bridge    *sub2Bridge
	mu        sync.Mutex
	sessions  map[string]loginSession
	automatic *autoAudioService
}

// The admin login is validated by Sub2API on every API call. Only a random,
// HttpOnly cookie is retained by this page; it never receives the backend key.
func (a *application) session(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Token string `json:"token"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Token) > 16384 {
		a.writeError(w, 400, "Invalid session request")
		return
	}
	if err := a.bridge.verifyAdmin(r.Context(), request.Token); err != nil {
		a.authError(w, err)
		return
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		a.writeError(w, 500, "Session creation failed")
		return
	}
	id := hex.EncodeToString(secret[:])
	// Expired sessions are discarded on login and on use. A fixed cap also
	// prevents a browser repeatedly opening the embed from growing this map.
	a.mu.Lock()
	for key, session := range a.sessions {
		if time.Now().After(session.expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= 1024 {
		a.mu.Unlock()
		a.writeError(w, 503, "Session limit reached")
		return
	}
	a.sessions[id] = loginSession{token: request.Token, expires: time.Now().Add(8 * time.Hour)}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "sub2_intelligence", Value: id, Path: a.cfg.MountPath,
		HttpOnly: true, Secure: strings.HasPrefix(a.cfg.PublicOrigin, "https://"), SameSite: http.SameSiteStrictMode, MaxAge: 8 * 3600})
	w.Write([]byte(`{"ok":true}`))
}

func (a *application) authError(w http.ResponseWriter, err error) {
	status := 503
	var upstream *bridgeError
	if errors.As(err, &upstream) && (upstream.status == 401 || upstream.status == 403) {
		status = upstream.status
	}
	a.writeError(w, status, "Administrator session validation failed")
}

func (a *application) writeError(w http.ResponseWriter, status int, message string) {
	status, body := apiError(status, message)
	w.WriteHeader(status)
	w.Write(body)
}

func (a *application) dispatch(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("sub2_intelligence")
	if err != nil {
		a.writeError(w, 401, "Please open this page from the Sub2API administrator menu")
		return
	}
	a.mu.Lock()
	session, ok := a.sessions[cookie.Value]
	if ok && time.Now().After(session.expires) {
		delete(a.sessions, cookie.Value)
		ok = false
	}
	a.mu.Unlock()
	if !ok {
		a.writeError(w, 401, "Session expired; reopen this page from Sub2API")
		return
	}
	// Role changes and revoked logins apply even to cookies already issued.
	if err := a.bridge.verifyAdmin(r.Context(), session.token); err != nil {
		a.authError(w, err)
		return
	}
	var request struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Path) > 2048 {
		a.writeError(w, 400, "Invalid operation")
		return
	}
	var status int
	var body []byte
	if request.Path == autoAudioAPI && a.automatic != nil {
		status, body = a.automatic.dispatch(request.Method, request.Body)
	} else {
		status, body = a.bridge.dispatch(r.Context(), request.Method, request.Path, request.Body)
	}
	w.WriteHeader(status)
	w.Write(body)
}

func (a *application) imageIngressControl(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("sub2_intelligence")
	if err != nil {
		a.writeError(w, 401, "Please open this page from the Sub2API administrator menu")
		return
	}
	a.mu.Lock()
	session, ok := a.sessions[cookie.Value]
	if ok && time.Now().After(session.expires) {
		delete(a.sessions, cookie.Value)
		ok = false
	}
	a.mu.Unlock()
	if !ok {
		a.writeError(w, 401, "Session expired; reopen this page from Sub2API")
		return
	}
	if err := a.bridge.verifyAdmin(r.Context(), session.token); err != nil {
		a.authError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var request struct {
		Action string          `json:"action"`
		Days   int             `json:"days"`
		Config json.RawMessage `json:"config"`
	}
	if json.NewDecoder(r.Body).Decode(&request) != nil {
		a.writeError(w, 400, "Invalid image ingress operation")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var result any
	switch request.Action {
	case "health":
		result = map[string]any{}
		err = a.bridge.imageIngressCall(ctx, http.MethodGet, "/_image_ingress_control/health", nil, &result)
	case "config":
		result = map[string]any{}
		err = a.bridge.imageIngressCall(ctx, http.MethodGet, "/_image_ingress_control/config", nil, &result)
	case "stats":
		days := request.Days
		if days < 1 || days > 7 {
			days = 1
		}
		result = map[string]any{}
		err = a.bridge.imageIngressCall(ctx, http.MethodGet, "/_image_ingress_control/stats?days="+strconv.Itoa(days), nil, &result)
	case "update":
		var cfg map[string]any
		if json.Unmarshal(request.Config, &cfg) != nil {
			a.writeError(w, 400, "Invalid image ingress configuration")
			return
		}
		result = map[string]any{}
		err = a.bridge.imageIngressCall(ctx, http.MethodPost, "/_image_ingress_control/config", cfg, &result)
	default:
		a.writeError(w, 400, "Unknown image ingress operation")
		return
	}
	if err != nil {
		a.writeError(w, 502, err.Error())
		return
	}
	json.NewEncoder(w).Encode(result)
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	path := strings.TrimPrefix(r.URL.Path, a.cfg.MountPath)
	if r.URL.Path == a.cfg.MountPath && r.Method == http.MethodGet {
		// Static HTML contains no account data. All reads and writes below it
		// require a live admin session, including viewing historical records.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data: blob:; font-src data:; frame-src 'self' about: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		w.Write(candy.NativeUI())
		return
	}
	if r.URL.Path == a.cfg.MountPath+"image-ingress/" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		w.Write(imageIngressHTML)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if !strings.HasPrefix(r.URL.Path, a.cfg.MountPath) {
		a.writeError(w, 404, "Not found")
		return
	}
	// State changes require the configured same-origin panel, as well as a
	// validated admin session. No permissive CORS or unauthenticated actions.
	if r.Method != http.MethodPost {
		a.writeError(w, 405, "Method not allowed")
		return
	}
	if r.Header.Get("Origin") != a.cfg.PublicOrigin {
		a.writeError(w, 403, "Invalid origin")
		return
	}
	switch path {
	case "api/session":
		a.session(w, r)
	case "api/dispatch":
		a.dispatch(w, r)
	case "image-ingress/api/session":
		a.session(w, r)
	case "image-ingress/api/control":
		a.imageIngressControl(w, r)
	default:
		a.writeError(w, 404, "Not found")
	}
}

func main() {
	configFile := flag.String("config", "config.json", "Path to service configuration")
	flag.Parse()
	data, err := os.ReadFile(*configFile)
	if err != nil {
		log.Fatal(err)
	}
	cfg := config{Listen: "127.0.0.1:18321", MountPath: "/intelligence/", ImageIngressURL: "http://127.0.0.1:18319", StateFile: "data/state.json"}
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Fatal(err)
	}
	u, err := url.Parse(cfg.Sub2URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || cfg.AdminKey == "" || cfg.PublicOrigin == "" || !strings.HasPrefix(cfg.MountPath, "/") || !strings.HasSuffix(cfg.MountPath, "/") {
		log.Fatal("sub2_url, admin_key, public_origin and an absolute mount_path ending in slash are required")
	}
	bridge := &sub2Bridge{baseURL: strings.TrimRight(cfg.Sub2URL, "/"), adminKey: cfg.AdminKey,
		imageIngressURL: strings.TrimRight(cfg.ImageIngressURL, "/"),
		client:          &http.Client{Timeout: 11 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	// Records have their own configured file, independent of Sub2's install
	// directory and binary replacement during its normal update process.
	if err := candy.InitializeNative(cfg.StateFile, bridge.accounts, bridge.execute); err != nil {
		log.Fatal(err)
	}
	app := &application{cfg: cfg, bridge: bridge, sessions: make(map[string]loginSession)}
	app.automatic, err = newAutoAudio(cfg.StateFile+".auto-audio.json", bridge)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: cfg.Listen, Handler: app, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	automaticDone := make(chan struct{})
	go func() { defer close(automaticDone); app.automatic.loop(ctx) }()
	go func() {
		<-ctx.Done()
		<-automaticDone
		candy.Quiesce()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	log.Printf("Intelligence checks listening on %s%s", cfg.Listen, cfg.MountPath)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
