package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	kanbanSessionCookieName = "kanban_session"
	kanbanSessionTTL        = 12 * time.Hour
)

// AuthConfig configures optional protected-mode login gating for kanband.
// It implements the exact same signed redirect handoff protocol used by
// https://tacitsoft.dev/login -> tsctl.tacitsoft.dev (tsctl_identity,
// tsctl_exp, tsctl_nonce, tsctl_sig) and persists an HttpOnly signed session
// cookie (kanban_session). When ProtectedMode is false (the default for local
// workstation runs), all requests pass through without gating.
type AuthConfig struct {
	ProtectedMode     bool
	LoginURL          string
	SharedLoginKey    string
	AllowedIdentities []string
	AllowedDomains    []string
	AllowedHosts      []string
	APIKey            string
	SecureCookies     bool
	TrustFwdProto     bool
}

// AuthConfigFromEnv loads kanband protected-mode auth settings from env vars.
func AuthConfigFromEnv() AuthConfig {
	return AuthConfig{
		ProtectedMode:     envBool("KANBAN_PROTECTED_MODE", false),
		LoginURL:          strings.TrimSpace(os.Getenv("KANBAN_LOGIN_URL")),
		SharedLoginKey:    strings.TrimSpace(os.Getenv("KANBAN_SHARED_LOGIN_KEY")),
		AllowedIdentities: normalizeLowerCSV(os.Getenv("KANBAN_ALLOWED_IDENTITIES")),
		AllowedDomains:    normalizeLowerCSV(os.Getenv("KANBAN_ALLOWED_DOMAINS")),
		AllowedHosts:      normalizeLowerCSV(os.Getenv("KANBAN_ALLOWED_HOSTS")),
		APIKey:            strings.TrimSpace(os.Getenv("KANBAN_API_KEY")),
		SecureCookies:     envBool("KANBAN_SECURE_COOKIES", false),
		TrustFwdProto:     envBool("KANBAN_TRUST_FORWARDED_PROTO", false),
	}
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func normalizeLowerCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(strings.ToLower(part))
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func (c AuthConfig) hostAllowed(r *http.Request) bool {
	if len(c.AllowedHosts) == 0 {
		return true
	}
	host := requestHostname(r)
	if host == "" {
		return false
	}
	for _, allowed := range c.AllowedHosts {
		if host == allowed {
			return true
		}
	}
	return false
}

func (c AuthConfig) authorizeMachine(r *http.Request) bool {
	if c.APIKey == "" {
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	return subtle.ConstantTimeCompare([]byte(token), []byte(c.APIKey)) == 1
}

func (c AuthConfig) identityAllowed(identity string) bool {
	id := strings.ToLower(strings.TrimSpace(identity))
	if id == "" {
		return false
	}
	if len(c.AllowedIdentities) == 0 && len(c.AllowedDomains) == 0 {
		return true
	}
	for _, allowed := range c.AllowedIdentities {
		if id == allowed {
			return true
		}
	}
	if at := strings.LastIndex(id, "@"); at > 0 && at < len(id)-1 {
		domain := id[at+1:]
		for _, allowedDomain := range c.AllowedDomains {
			if domain == allowedDomain {
				return true
			}
		}
	}
	return false
}

func (c AuthConfig) requestScheme(r *http.Request) string {
	if c.TrustFwdProto {
		if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto != "" {
			return strings.ToLower(proto)
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func (c AuthConfig) secureCookie(r *http.Request) bool {
	return c.SecureCookies || c.requestScheme(r) == "https"
}

func requestHostname(r *http.Request) string {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if host == "" {
		return ""
	}
	if parsed, err := url.Parse("//" + host); err == nil && parsed.Hostname() != "" {
		return strings.ToLower(parsed.Hostname())
	}
	return host
}

func (c AuthConfig) sign(payload string) string {
	mac := hmac.New(sha256.New, []byte(c.SharedLoginKey))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (c AuthConfig) validSig(payload, sig string) bool {
	if c.SharedLoginKey == "" || sig == "" {
		return false
	}
	expected := c.sign(payload)
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(expected)) == 1
}

func (c AuthConfig) sessionIdentity(r *http.Request) (string, bool) {
	if c.SharedLoginKey == "" {
		return "", false
	}
	cookie, err := r.Cookie(kanbanSessionCookieName)
	if err != nil {
		return "", false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 4 {
		return "", false
	}
	idBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	identity := strings.ToLower(strings.TrimSpace(string(idBytes)))
	expiry := strings.TrimSpace(parts[1])
	nonce := strings.TrimSpace(parts[2])
	sig := strings.TrimSpace(parts[3])
	if identity == "" || expiry == "" || nonce == "" || sig == "" {
		return "", false
	}
	expUnix, err := strconv.ParseInt(expiry, 10, 64)
	if err != nil || time.Now().UTC().After(time.Unix(expUnix, 0).UTC()) {
		return "", false
	}
	payload := strings.Join([]string{identity, expiry, nonce}, "\n")
	if !c.validSig(payload, sig) {
		return "", false
	}
	return identity, true
}

func (c AuthConfig) setSessionCookie(w http.ResponseWriter, r *http.Request, identity string) error {
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		return fmt.Errorf("generate session nonce: %w", err)
	}
	expires := time.Now().UTC().Add(kanbanSessionTTL)
	expiry := strconv.FormatInt(expires.Unix(), 10)
	encodedID := base64.RawURLEncoding.EncodeToString([]byte(identity))
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	payload := strings.Join([]string{identity, expiry, nonce}, "\n")
	sig := c.sign(payload)
	http.SetCookie(w, &http.Cookie{
		Name:     kanbanSessionCookieName,
		Value:    strings.Join([]string{encodedID, expiry, nonce, sig}, "."),
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   c.secureCookie(r),
	})
	return nil
}

func (c AuthConfig) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     kanbanSessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   c.secureCookie(r),
	})
}

func (c AuthConfig) consumeSharedLoginAssertion(w http.ResponseWriter, r *http.Request) (bool, error) {
	q := r.URL.Query()
	identity := strings.ToLower(strings.TrimSpace(q.Get("tsctl_identity")))
	expiry := strings.TrimSpace(q.Get("tsctl_exp"))
	nonce := strings.TrimSpace(q.Get("tsctl_nonce"))
	sig := strings.TrimSpace(q.Get("tsctl_sig"))
	if identity == "" && expiry == "" && nonce == "" && sig == "" {
		return false, nil
	}
	if c.SharedLoginKey == "" {
		return false, fmt.Errorf("shared login key not configured")
	}
	if identity == "" || expiry == "" || nonce == "" || sig == "" {
		return false, fmt.Errorf("shared login assertion is incomplete")
	}
	expUnix, err := strconv.ParseInt(expiry, 10, 64)
	if err != nil {
		return false, fmt.Errorf("invalid shared login expiry")
	}
	if time.Now().UTC().After(time.Unix(expUnix, 0).UTC()) {
		return false, fmt.Errorf("expired shared login assertion")
	}
	audience := requestHostname(r)
	if audience == "" {
		return false, fmt.Errorf("missing shared login audience")
	}
	payload := strings.Join([]string{identity, audience, expiry, nonce}, "\n")
	if !c.validSig(payload, sig) {
		return false, fmt.Errorf("invalid shared login signature")
	}
	if !c.identityAllowed(identity) {
		return false, fmt.Errorf("shared login identity not allowed")
	}
	if err := c.setSessionCookie(w, r, identity); err != nil {
		return false, err
	}
	cleanURL := cleanSharedLoginQuery(r)
	http.Redirect(w, r, cleanURL.String(), http.StatusFound)
	return true, nil
}

func cleanSharedLoginQuery(r *http.Request) *url.URL {
	u := *r.URL
	u.Scheme = ""
	u.Host = ""
	q := u.Query()
	q.Del("tsctl_identity")
	q.Del("tsctl_exp")
	q.Del("tsctl_nonce")
	q.Del("tsctl_sig")
	u.RawQuery = q.Encode()
	if u.Path == "" {
		u.Path = "/"
	}
	return &u
}

func (c AuthConfig) loginRedirectURL(r *http.Request) (string, error) {
	login, err := url.Parse(c.LoginURL)
	if err != nil {
		return "", err
	}
	if login.Scheme == "" || login.Host == "" {
		return "", fmt.Errorf("login URL must be absolute")
	}
	rd := *r.URL
	rd.Scheme = c.requestScheme(r)
	rd.Host = r.Host
	if rd.Path == "" {
		rd.Path = "/"
	}
	q := login.Query()
	q.Set("rd", rd.String())
	login.RawQuery = q.Encode()
	return login.String(), nil
}

func wantsBrowserRedirect(r *http.Request) bool {
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if accept == "" {
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	}
	return strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*")
}

func applyHubSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("X-Frame-Options", "DENY")
}

func (h *HubServer) wrapAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		applyHubSecurityHeaders(w)
		h.mu.RLock()
		cfg := h.authCfg
		h.mu.RUnlock()

		if r.URL.Path != "/healthz" && !cfg.hostAllowed(r) {
			http.Error(w, "host not allowed", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/logout" && cfg.ProtectedMode {
			cfg.clearSessionCookie(w, r)
			if cfg.LoginURL != "" {
				http.Redirect(w, r, cfg.LoginURL, http.StatusFound)
				return
			}
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		if !cfg.ProtectedMode || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if cfg.authorizeMachine(r) {
			next.ServeHTTP(w, r)
			return
		}
		identity, ok := cfg.sessionIdentity(r)
		if !ok {
			handled, err := cfg.consumeSharedLoginAssertion(w, r)
			if handled {
				return
			}
			if err != nil {
				log.Printf("kanband auth rejected assertion path=%s err=%v", r.URL.Path, err)
				http.Error(w, "invalid shared login", http.StatusUnauthorized)
				return
			}
			if cfg.LoginURL != "" && wantsBrowserRedirect(r) {
				if target, err := cfg.loginRedirectURL(r); err == nil {
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
			}
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if !cfg.identityAllowed(identity) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
