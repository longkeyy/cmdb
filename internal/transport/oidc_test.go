package transport

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

func TestOIDCBrowserAndMCPIsolation(t *testing.T) {
	h, _, tokens := testHTTP(t, &fakeCaller{})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	p := httptest.NewTLSServer(mux)
	defer p.Close()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/keys", "userinfo_endpoint": p.URL + "/user"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"sub": "abc", "groups": []string{"ops"}})
	})
	secret := t.TempDir() + "/secret"
	if err := os.WriteFile(secret, []byte("s"), 0600); err != nil {
		t.Fatal(err)
	}
	const base = "https://cmdb.test"
	t.Setenv("CMDB_PUBLIC_URL", base)
	for name, value := range map[string]string{"ISSUER": p.URL, "CLIENT_ID": "cmdb", "CLIENT_SECRET_FILE": secret, "EDITOR_GROUP": "ops", "READER_GROUP": "read", "REDIRECT_URL": base + oidcCallback} {
		t.Setenv("CMDB_OIDC_"+name, value)
	}
	a := h.options.Auth
	if err := a.ConfigureWeb(os.Stderr); err != nil {
		t.Fatal(err)
	}
	h.options.UI = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	h.options.AllowedHosts = []string{a.PublicHost}
	if a.oidc.role([]string{"other"}) != "" || a.oidc.role([]string{"read"}) != "reader" {
		t.Fatal("role mapping")
	}
	get := func(path string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", base+path, nil)
		if c != nil {
			r.AddCookie(c)
		}
		if strings.HasPrefix(path, oidcCallback) || path == "/" {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(oidc.ClientContext(r.Context(), p.Client())))
		return w
	}
	start := get(oidcLogin, nil).Result()
	dest, err := start.Location()
	if err != nil {
		t.Fatal(err)
	}
	q := dest.Query()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != q.Get("code_challenge") {
			t.Error("PKCE")
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
		b, _ := json.Marshal(map[string]any{"iss": p.URL, "aud": "cmdb", "sub": "abc", "exp": time.Now().Add(time.Hour).Unix(), "nonce": q.Get("nonce")})
		sig, _ := signer.Sign(b)
		raw, _ := sig.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id_token": raw, "access_token": "access", "token_type": "Bearer"})
	})
	path := oidcCallback + "?code=ok&state=" + url.QueryEscape(q.Get("state"))
	if get(path, nil).Header().Get("Location") != "/?oidc=error" {
		t.Fatal("unbound flow")
	}
	c := start.Cookies()[0]
	done := get(path, c).Result()
	if done.Header.Get("Location") != "/" || get(path, c).Header().Get("Location") != "/?oidc=error" {
		t.Fatal("callback or replay", done.Header.Get("Location"))
	}
	browser := done.Cookies()[1]
	if get("/", nil).Code != 200 {
		t.Fatal("cross-site landing navigation rejected")
	}
	if !strings.Contains(get("/api/v1/auth/session", browser).Body.String(), "oidc:abc") {
		t.Fatal("no session")
	}
	p.Close()
	if get(oidcLogin, nil).Header().Get("Location") != "/?oidc=error" {
		t.Fatal("outage")
	}
	for _, cookie := range []*http.Cookie{nil, browser} {
		if res := get("/mcp", cookie); res.Code != 401 || res.Header().Get("Location") != "" {
			t.Fatal("MCP auth", res.Code)
		}
	}
	r := httptest.NewRequest("POST", "http://cmdb.test/api/v1/auth/login", strings.NewReader(`{"token":"`+tokens["reader"]+`"}`))
	r.Header.Set("Origin", base)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !w.Result().Cookies()[0].Secure {
		t.Fatal("local login", w.Code)
	}
	r = httptest.NewRequest("GET", base+"/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+tokens["reader"])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Fatal("MCP bearer did not reach handler", w.Code)
	}
}

func TestOIDCConfigFailureKeepsLocalAndMCP(t *testing.T) {
	h, _, tokens := testHTTP(t, &fakeCaller{})
	a := h.options.Auth
	t.Setenv("CMDB_PUBLIC_URL", "https://cmdb.test")
	t.Setenv("CMDB_OIDC_ISSUER", "invalid")
	t.Setenv("CMDB_OIDC_REDIRECT_URL", "https://other.test"+oidcCallback)
	var diagnostics strings.Builder
	if err := a.ConfigureWeb(&diagnostics); err != nil || diagnostics.Len() == 0 || a.oidc != nil || a.PublicHost != "cmdb.test" {
		t.Fatal("unsafe fallback", err)
	}
	h.options.AllowedHosts = []string{a.PublicHost}
	r := httptest.NewRequest("GET", "https://cmdb.test/mcp", nil)
	if !a.Login(httptest.NewRecorder(), r, tokens["reader"]).OK {
		t.Fatal("local login failed")
	}
	r.Header.Set("Authorization", "Bearer "+tokens["reader"])
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Fatal("MCP bearer did not reach handler", w.Code)
	}
	t.Setenv("CMDB_PUBLIC_URL", "http://cmdb.test")
	if a.ConfigureWeb(&diagnostics) == nil {
		t.Fatal("invalid public URL accepted")
	}
}

func TestMCPBehindLoopbackProxy(t *testing.T) {
	h, _, tokens := testHTTP(t, &fakeCaller{})
	h.options.Auth.PublicHost = "cmdb.test"
	h.options.AllowedHosts = []string{"cmdb.test"}
	server := httptest.NewServer(h)
	defer server.Close()
	for _, tc := range []struct {
		host, token string
		status      int
	}{
		{"cmdb.test", tokens["reader"], 200},
		{"cmdb.test", "invalid", 401},
		{"other.test", tokens["reader"], 403},
	} {
		req, err := http.NewRequest("POST", server.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tc.token)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status || res.Header.Get("Location") != "" {
			t.Fatalf("%s expected %d got %d", tc.host, tc.status, res.StatusCode)
		}
	}
}
