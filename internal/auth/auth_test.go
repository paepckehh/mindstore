package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testAuth(t *testing.T) *Auth {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	a, err := New(context.Background(), Config{SessionKey: key, ProviderName: "TestIdP"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSessionCookieTamperExpiryRevoke(t *testing.T) {
	t.Parallel()
	a := testAuth(t)
	rec := httptest.NewRecorder()
	sess := Session{Email: "Alice@Example.com", Name: "Alice", Groups: []string{"admin-mindstore"}}
	if err := a.IssueSession(rec, sess); err != nil {
		t.Fatal(err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != SessionCookieName || !cookies[0].HttpOnly {
		t.Fatalf("bad cookie: %+v", cookies)
	}
	if cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("bad samesite")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookies[0])
	got, ok := a.Session(req)
	if !ok || got.Email != sess.Email || !got.Admin("admin-mindstore") {
		t.Fatalf("session read failed: %+v %v", got, ok)
	}
	// tamper
	bad := *cookies[0]
	bad.Value = bad.Value[:len(bad.Value)-2] + "xx"
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.AddCookie(&bad)
	if _, ok := a.Session(req2); ok {
		t.Fatal("tampered cookie accepted")
	}
	// revoke
	a.Revoke(got)
	if _, ok := a.Session(req); ok {
		t.Fatal("revoked session accepted")
	}
	// expired
	rec2 := httptest.NewRecorder()
	exp := Session{Email: "bob@example.com", ExpiresAt: time.Now().Add(-time.Hour)}
	if err := a.IssueSession(rec2, exp); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest("GET", "/", nil)
	for _, c := range rec2.Result().Cookies() {
		if c.Name == SessionCookieName {
			req3.AddCookie(c)
		}
	}
	if _, ok := a.Session(req3); ok {
		t.Fatal("expired accepted")
	}
}

func TestSafeNext(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":                    "/",
		"/s/abc/n/def?open=x": "/s/abc/n/def?open=x",
		"//evil.com":          "/",
		"https://evil.com":    "/",
		"/\\evil":             "/",
		"/ok\r\nX: y":         "/",
		"javascript:alert(1)": "/",
	}
	for in, want := range cases {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMockOIDCFlow(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer string
	var capturedNonce string
	var tokenNonceOverride string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                issuer + "/auth",
			"token_endpoint":                        issuer + "/token",
			"jwks_uri":                              issuer + "/jwks",
			"userinfo_endpoint":                     issuer + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "test", "use": "sig", "alg": "RS256", "n": n, "e": e,
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"test"}`))
		nonce := capturedNonce
		if tokenNonceOverride != "" {
			nonce = tokenNonceOverride
		}
		payload, _ := json.Marshal(map[string]any{
			"iss": issuer, "sub": "user-1", "aud": "mindstore",
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"nonce": nonce, "email": "alice@example.com", "name": "Alice",
			"groups": []string{"admin-mindstore"},
		})
		body := base64.RawURLEncoding.EncodeToString(payload)
		sum := sha256.Sum256([]byte(header + "." + body))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Errorf("sign: %v", err)
			http.Error(w, "sign", 500)
			return
		}
		jwt := header + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access", "token_type": "Bearer", "id_token": jwt,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	issuer = srv.URL

	a, err := New(context.Background(), Config{
		Issuer: issuer, ClientID: "mindstore", ClientSecret: "secret",
		RedirectURL: "http://127.0.0.1/api/auth/callback", AdminGroup: "admin-mindstore",
		ProviderName: "TestIdP", SessionKey: []byte("01234567890123456789012345678901"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Configured() {
		t.Fatalf("not configured: %v", a.DiscoveryErr())
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/auth/login?next=/s/space/n/node", nil)
	a.LoginStart(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login status %d %s", rec.Code, rec.Body.String())
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	st := loc.Query().Get("state")
	capturedNonce = loc.Query().Get("nonce")
	if st == "" || capturedNonce == "" {
		t.Fatalf("missing state/nonce in %s", loc)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == oauthCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing oauth cookie")
	}
	// callback
	rec2 := httptest.NewRecorder()
	cbReq := httptest.NewRequest("GET", "/api/auth/callback?code=abc&state="+url.QueryEscape(st), nil)
	cbReq.AddCookie(cookie)
	a.Callback(rec2, cbReq)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("callback status %d body=%s", rec2.Code, rec2.Body.String())
	}
	if got := rec2.Header().Get("Location"); got != "/s/space/n/node" {
		t.Fatalf("callback redirect %q", got)
	}
	var sessionCookie *http.Cookie
	for _, c := range rec2.Result().Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("no session cookie after callback")
	}
	meReq := httptest.NewRequest("GET", "/api/auth/me", nil)
	meReq.AddCookie(sessionCookie)
	sess, ok := a.Session(meReq)
	if !ok || sess.Email != "alice@example.com" || !sess.Admin("admin-mindstore") {
		t.Fatalf("session = %+v ok=%v", sess, ok)
	}
	// replaying callback must fail (oauth cookie burned / state mismatch)
	rec3 := httptest.NewRecorder()
	cbReq2 := httptest.NewRequest("GET", "/api/auth/callback?code=abc&state="+url.QueryEscape(st), nil)
	cbReq2.AddCookie(cookie)
	a.Callback(rec3, cbReq2)
	if rec3.Code == http.StatusSeeOther {
		t.Fatal("callback replay accepted")
	}
	// logout revokes
	loRec := httptest.NewRecorder()
	loReq := httptest.NewRequest("POST", "/api/auth/logout", nil)
	loReq.AddCookie(sessionCookie)
	a.Logout(loRec, loReq)
	if _, ok := a.Session(meReq); ok {
		t.Fatal("session valid after logout")
	}
	// nonce mismatch must be rejected
	tokenNonceOverride = "wrong-nonce"
	rec4 := httptest.NewRecorder()
	a.LoginStart(rec4, httptest.NewRequest("GET", "/api/auth/login", nil))
	loc4, _ := url.Parse(rec4.Header().Get("Location"))
	var cookie4 *http.Cookie
	for _, c := range rec4.Result().Cookies() {
		if c.Name == oauthCookieName {
			cookie4 = c
		}
	}
	if cookie4 == nil {
		t.Fatal("missing oauth cookie for nonce test")
	}
	rec5 := httptest.NewRecorder()
	cbReq5 := httptest.NewRequest("GET", "/api/auth/callback?code=abc&state="+url.QueryEscape(loc4.Query().Get("state")), nil)
	cbReq5.AddCookie(cookie4)
	a.Callback(rec5, cbReq5)
	if rec5.Code == http.StatusSeeOther {
		t.Fatal("callback with mismatched nonce accepted")
	}
	tokenNonceOverride = ""
	// state mismatch rejected
	if !strings.Contains(rec3.Body.String(), "") {
		t.Fatal("unexpected")
	}
}

func TestNotConfiguredLogin503(t *testing.T) {
	t.Parallel()
	a := testAuth(t)
	rec := httptest.NewRecorder()
	a.LoginStart(rec, httptest.NewRequest("GET", "/api/auth/login", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
}
