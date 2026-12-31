package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jmh-devel/kanban/internal/registry"
)

func newTestProtectedHub(t *testing.T, authCfg AuthConfig) *HubServer {
	t.Helper()
	cfg := registry.ServerConfig{
		ListenAddr:      "127.0.0.1:0",
		CacheDir:        t.TempDir(),
		CacheTTLSeconds: 60,
	}
	hub, err := NewHubServer(t.TempDir()+"/server.json", cfg, nil, nil)
	if err != nil {
		t.Fatalf("NewHubServer: %v", err)
	}
	hub.SetAuthConfig(authCfg)
	return hub
}

func TestProtectedModeRedirectsBrowserAndBlocksAPI(t *testing.T) {
	hub := newTestProtectedHub(t, AuthConfig{
		ProtectedMode:     true,
		LoginURL:          "https://tacitsoft.dev/login",
		SharedLoginKey:    "test-shared-secret",
		AllowedIdentities: []string{"joel@tacitsoft.dev"},
		AllowedHosts:      []string{"kanban.tacitsoft.dev"},
		APIKey:            "machine-token-123",
		SecureCookies:     true,
		TrustFwdProto:     true,
	})
	handler := hub.Handler()

	// 1. /healthz stays accessible without auth or Host match
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18194/healthz", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz expected 200, got %d", rec.Code)
	}

	// 2. Unauthenticated browser GET / redirects to tacitsoft.dev/login?rd=...
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/", nil)
	req.Host = "kanban.tacitsoft.dev"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Accept", "text/html")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("browser GET / expected 302, got %d", rec.Code)
	}
	wantLoc := "https://tacitsoft.dev/login?rd=" + url.QueryEscape("https://kanban.tacitsoft.dev/")
	if got := rec.Header().Get("Location"); got != wantLoc {
		t.Fatalf("Location = %q, want %q", got, wantLoc)
	}

	// 3. Unauthenticated API returns 401
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/api/catalog", nil)
	req.Host = "kanban.tacitsoft.dev"
	req.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth API expected 401, got %d", rec.Code)
	}

	// 4. Machine Bearer token passes API
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/api/catalog", nil)
	req.Host = "kanban.tacitsoft.dev"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer machine-token-123")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer API expected 200, got %d", rec.Code)
	}

	// 5. Wrong Host header is rejected 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://evil.example/", nil)
	req.Host = "evil.example"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong host expected 400, got %d", rec.Code)
	}
}

func TestSharedLoginAssertionSetsSessionCookieAndGrantsAccess(t *testing.T) {
	authCfg := AuthConfig{
		ProtectedMode:     true,
		LoginURL:          "https://tacitsoft.dev/login",
		SharedLoginKey:    "test-shared-secret",
		AllowedIdentities: []string{"joel@tacitsoft.dev"},
		AllowedHosts:      []string{"kanban.tacitsoft.dev"},
		SecureCookies:     true,
		TrustFwdProto:     true,
	}
	hub := newTestProtectedHub(t, authCfg)
	handler := hub.Handler()

	identity := "joel@tacitsoft.dev"
	audience := "kanban.tacitsoft.dev"
	exp := strconv.FormatInt(time.Now().UTC().Add(2*time.Minute).Unix(), 10)
	nonce := "abcdef0123456789"
	sig := authCfg.sign(strings.Join([]string{identity, audience, exp, nonce}, "\n"))

	q := url.Values{
		"tsctl_identity": {identity},
		"tsctl_exp":      {exp},
		"tsctl_nonce":    {nonce},
		"tsctl_sig":      {sig},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/?"+q.Encode(), nil)
	req.Host = "kanban.tacitsoft.dev"
	req.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("assertion expected 302 clean redirect, got %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Fatalf("clean redirect = %q, want /", loc)
	}
	cookies := rec.Result().Cookies()
	var sess *http.Cookie
	for _, c := range cookies {
		if c.Name == kanbanSessionCookieName {
			sess = c
		}
	}
	if sess == nil || !sess.HttpOnly || !sess.Secure {
		t.Fatalf("expected HttpOnly+Secure kanban_session cookie, got %+v", sess)
	}

	// Subsequent /api/catalog request with the session cookie succeeds
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/api/catalog", nil)
	req2.Host = "kanban.tacitsoft.dev"
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.AddCookie(sess)
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("authenticated /api/catalog expected 200, got %d", rec2.Code)
	}

	// Invalid signature is rejected 401
	q.Set("tsctl_sig", "deadbeef")
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "http://kanban.tacitsoft.dev/?"+q.Encode(), nil)
	req3.Host = "kanban.tacitsoft.dev"
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("bad sig expected 401, got %d", rec3.Code)
	}
}
