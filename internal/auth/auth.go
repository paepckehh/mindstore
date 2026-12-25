// Package auth implements OIDC login and signed-cookie sessions.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	SessionCookieName = "mindstore_session"
	oauthCookieName   = "mindstore_oauth"
	SessionTTL        = 21 * 24 * time.Hour
	oauthTTL          = 10 * time.Minute
	discoveryTimeout  = 15 * time.Second
	oidcOpTimeout     = 30 * time.Second
)

var ErrNotConfigured = errors.New("oidc not configured")

type Config struct {
	Issuer        string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	AdminGroup    string
	ProviderName  string
	SessionKey    []byte
	SecureCookies bool
}

type Session struct {
	Email     string    `json:"email"`
	Name      string    `json:"name,omitempty"`
	Groups    []string  `json:"groups,omitempty"`
	SID       string    `json:"sid"`
	IssuedAt  time.Time `json:"iat"`
	ExpiresAt time.Time `json:"exp"`
}

func (s *Session) Admin(adminGroup string) bool {
	if adminGroup == "" {
		return false
	}
	for _, g := range s.Groups {
		if g == adminGroup {
			return true
		}
	}
	return false
}

type Auth struct {
	cfg          Config
	provider     *oidc.Provider
	oauth2       *oauth2.Config
	verifier     *oidc.IDTokenVerifier
	client       *http.Client
	discoveryErr error

	mu         sync.Mutex
	revoked    map[string]time.Time
	usedStates map[string]time.Time
}

func New(ctx context.Context, cfg Config) (*Auth, error) {
	if len(cfg.SessionKey) < 32 {
		return nil, fmt.Errorf("session key must be at least 32 bytes")
	}
	if cfg.ProviderName == "" {
		cfg.ProviderName = "Authelia"
	}
	a := &Auth{cfg: cfg, revoked: map[string]time.Time{}, usedStates: map[string]time.Time{}}
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.RedirectURL == "" {
		a.discoveryErr = ErrNotConfigured
		return a, nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 20 * time.Second
	a.client = &http.Client{Timeout: 60 * time.Second, Transport: transport}
	dctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	provider, err := oidc.NewProvider(oidc.ClientContext(dctx, a.client), cfg.Issuer)
	if err != nil {
		a.discoveryErr = fmt.Errorf("oidc discovery: %w", err)
		slog.Warn("oidc discovery failed; login disabled until provider reachable", "error", err)
		return a, nil
	}
	a.provider = provider
	a.oauth2 = &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  cfg.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile", "groups"},
	}
	a.verifier = provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	return a, nil
}

func (a *Auth) Configured() bool     { return a.provider != nil }
func (a *Auth) DiscoveryErr() error  { return a.discoveryErr }
func (a *Auth) ProviderName() string { return a.cfg.ProviderName }
func (a *Auth) AdminGroup() string   { return a.cfg.AdminGroup }

func (a *Auth) oidcCtx(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(r.Context(), oidcOpTimeout)
	if a.client != nil {
		ctx = oidc.ClientContext(ctx, a.client)
	}
	return ctx, cancel
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (a *Auth) Sign(raw []byte) string {
	mac := hmac.New(sha256.New, a.cfg.SessionKey)
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) VerifySigned(v string) ([]byte, error) {
	parts := strings.Split(v, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed signed value")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, a.cfg.SessionKey)
	mac.Write(raw)
	if subtle.ConstantTimeCompare(sig, mac.Sum(nil)) != 1 {
		return nil, errors.New("invalid signature")
	}
	return raw, nil
}

func (a *Auth) IssueSession(w http.ResponseWriter, s Session) error {
	if s.Email == "" {
		return errors.New("session email required")
	}
	if s.SID == "" {
		sid, err := randomToken(16)
		if err != nil {
			return err
		}
		s.SID = sid
	}
	now := time.Now().UTC()
	if s.IssuedAt.IsZero() {
		s.IssuedAt = now
	}
	if s.ExpiresAt.IsZero() {
		s.ExpiresAt = now.Add(SessionTTL)
	}
	payload, err := json.Marshal(s)
	if err != nil {
		return err
	}
	val := a.Sign(payload)
	cookie := &http.Cookie{
		Name:     SessionCookieName,
		Value:    val,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
		Expires:  s.ExpiresAt,
		MaxAge:   int(SessionTTL.Seconds()),
	}
	http.SetCookie(w, cookie)
	return nil
}

func (a *Auth) Session(r *http.Request) (*Session, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, false
	}
	raw, err := a.VerifySigned(c.Value)
	if err != nil {
		return nil, false
	}
	var s Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false
	}
	if s.Email == "" || s.SID == "" || time.Now().UTC().After(s.ExpiresAt) {
		return nil, false
	}
	a.mu.Lock()
	_, revoked := a.revoked[s.SID]
	a.mu.Unlock()
	if revoked {
		return nil, false
	}
	return &s, true
}

func (a *Auth) Revoke(s *Session) {
	if s == nil {
		return
	}
	a.mu.Lock()
	a.revoked[s.SID] = s.ExpiresAt
	for sid, exp := range a.revoked {
		if time.Now().After(exp) {
			delete(a.revoked, sid)
		}
	}
	a.mu.Unlock()
}

func (a *Auth) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

func (a *Auth) clearOAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookieName, Value: "", Path: "/api/auth/", HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

type oauthState struct {
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	Next     string    `json:"next"`
	Expires  time.Time `json:"exp"`
}

func (a *Auth) setOAuthCookie(w http.ResponseWriter, st oauthState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookieName, Value: a.Sign(raw), Path: "/api/auth/", HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, Expires: st.Expires, MaxAge: int(oauthTTL.Seconds()),
	})
	return nil
}

func (a *Auth) readOAuthCookie(r *http.Request) (oauthState, bool) {
	var st oauthState
	c, err := r.Cookie(oauthCookieName)
	if err != nil || c.Value == "" {
		return st, false
	}
	raw, err := a.VerifySigned(c.Value)
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, false
	}
	if time.Now().UTC().After(st.Expires) {
		return st, false
	}
	return st, true
}

func SafeNext(next string) string {
	if next == "" || len(next) > 512 {
		return "/"
	}
	for _, r := range next {
		if r < 0x20 {
			return "/"
		}
	}
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return next
}

func (a *Auth) LoginStart(w http.ResponseWriter, r *http.Request) {
	next := SafeNext(r.URL.Query().Get("next"))
	if _, ok := a.Session(r); ok {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if !a.Configured() {
		http.Error(w, "Der Anmeldedienst ist derzeit nicht konfiguriert oder nicht erreichbar.", http.StatusServiceUnavailable)
		return
	}
	state, err := randomToken(16)
	if err != nil {
		http.Error(w, "Anmeldestatus konnte nicht erzeugt werden.", http.StatusInternalServerError)
		return
	}
	nonce, err := randomToken(16)
	if err != nil {
		http.Error(w, "Anmeldestatus konnte nicht erzeugt werden.", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()
	st := oauthState{State: state, Nonce: nonce, Verifier: verifier, Next: next, Expires: time.Now().UTC().Add(oauthTTL)}
	if err := a.setOAuthCookie(w, st); err != nil {
		http.Error(w, "Anmeldestatus konnte nicht gespeichert werden.", http.StatusInternalServerError)
		return
	}
	authURL := a.oauth2.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("nonce", nonce))
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

type claims struct {
	Email  string   `json:"email"`
	Name   string   `json:"name"`
	Groups []string `json:"groups"`
}

func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) {
	st, ok := a.readOAuthCookie(r)
	a.clearOAuthCookie(w)
	if !ok {
		http.Error(w, "Die Anmeldesitzung ist abgelaufen. Bitte neu anmelden.", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	if q.Get("state") == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		http.Error(w, "Sicherheitsprüfung fehlgeschlagen. Bitte neu anmelden.", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	_, used := a.usedStates[st.State]
	if !used {
		a.usedStates[st.State] = st.Expires
	}
	now := time.Now().UTC()
	for k, exp := range a.usedStates {
		if now.After(exp) {
			delete(a.usedStates, k)
		}
	}
	a.mu.Unlock()
	if used {
		http.Error(w, "Dieser Anmeldevorgang wurde bereits verwendet. Bitte neu anmelden.", http.StatusBadRequest)
		return
	}
	if e := q.Get("error"); e != "" {
		slog.Warn("identity provider rejected login", "error", e, "description", q.Get("error_description"))
		http.Error(w, "Der Identitätsanbieter hat die Anmeldung abgelehnt.", http.StatusBadGateway)
		return
	}
	if !a.Configured() {
		http.Error(w, "Der Anmeldedienst ist nicht verfügbar.", http.StatusServiceUnavailable)
		return
	}
	code := q.Get("code")
	if code == "" {
		http.Error(w, "Kein Anmeldecode übermittelt.", http.StatusBadRequest)
		return
	}
	ctx, cancel := a.oidcCtx(r)
	tok, err := a.oauth2.Exchange(ctx, code, oauth2.VerifierOption(st.Verifier))
	cancel()
	if err != nil {
		http.Error(w, "Der Tokentausch ist fehlgeschlagen.", http.StatusBadGateway)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		http.Error(w, "Kein ID-Token erhalten.", http.StatusBadGateway)
		return
	}
	ctx, cancel = a.oidcCtx(r)
	idTok, err := a.verifier.Verify(ctx, rawID)
	if err != nil {
		cancel()
		http.Error(w, "ID-Token konnte nicht verifiziert werden.", http.StatusBadGateway)
		return
	}
	if st.Nonce == "" || subtle.ConstantTimeCompare([]byte(idTok.Nonce), []byte(st.Nonce)) != 1 {
		cancel()
		http.Error(w, "Sicherheitsprüfung fehlgeschlagen. Bitte neu anmelden.", http.StatusBadRequest)
		return
	}
	var cl claims
	if err := idTok.Claims(&cl); err != nil {
		cancel()
		http.Error(w, "Claims konnten nicht gelesen werden.", http.StatusBadGateway)
		return
	}
	if cl.Email == "" {
		if ui, err := a.provider.UserInfo(ctx, oauth2.StaticTokenSource(tok)); err == nil {
			_ = ui.Claims(&cl)
		}
	}
	cancel()
	if cl.Email == "" {
		http.Error(w, "Keine E-Mail-Adresse vom Identitätsanbieter erhalten.", http.StatusBadGateway)
		return
	}
	if addr, err := mail.ParseAddress(cl.Email); err == nil {
		cl.Email = addr.Address
	}
	if cl.Name == "" {
		cl.Name = cl.Email
	}
	name := cl.Email
	if addr, err := mail.ParseAddress(cl.Name); err == nil && addr.Name != "" {
		name = addr.Name
	} else if !strings.Contains(cl.Name, "@") {
		name = cl.Name
	}
	sess := Session{
		Email:     strings.ToLower(strings.TrimSpace(cl.Email)),
		Name:      name,
		Groups:    cl.Groups,
		IssuedAt:  time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(SessionTTL),
	}
	if err := a.IssueSession(w, sess); err != nil {
		http.Error(w, "Sitzung konnte nicht erstellt werden.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, SafeNext(st.Next), http.StatusSeeOther)
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if s, ok := a.Session(r); ok {
		a.Revoke(s)
	}
	a.clearSessionCookie(w)
	a.clearOAuthCookie(w)
}

func (a *Auth) Me(s *Session) map[string]any {
	admin := false
	if s != nil {
		admin = s.Admin(a.cfg.AdminGroup)
	}
	return map[string]any{
		"authenticated":   s != nil,
		"session":         s,
		"admin":           admin,
		"provider":        a.cfg.ProviderName,
		"login_available": a.Configured(),
	}
}
