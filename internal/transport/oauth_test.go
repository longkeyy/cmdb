package transport

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

func TestOAuthCodexFlow(t *testing.T) {
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host
		json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "authorization_endpoint": issuer + "/auth"})
	}))
	defer provider.Close()
	h, _, _ := testHTTP(t, &fakeCaller{})
	a := h.options.Auth
	a.PublicHost = "cmdb.test"
	a.oidc = &oidcClient{issuer: provider.URL, pending: make(map[string]loginFlow)}
	h.options.AllowedHosts = []string{a.PublicHost}
	const base = "https://cmdb.test"
	do := func(method, path, body string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if path == "/oauth/register" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method == "POST" {
			req.Header.Set("Origin", base)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req.WithContext(oidc.ClientContext(req.Context(), provider.Client())))
		if w.Code != status {
			t.Fatalf("%s expected %d got %d", path, status, w.Code)
		}
		return w
	}
	field := func(w *httptest.ResponseRecorder, key string) string {
		t.Helper()
		var v map[string]any
		if json.Unmarshal(w.Body.Bytes(), &v) != nil || v[key] == nil {
			t.Fatalf("missing %s", key)
		}
		return v[key].(string)
	}
	do("GET", "/.well-known/oauth-protected-resource/mcp", "", nil, 200)
	do("GET", "/.well-known/oauth-authorization-server", "", nil, 200)
	const redirect = "http://127.0.0.1:54780/callback/-TF3ExrkKxcI"
	reg := `{"client_name":"Codex","redirect_uris":["` + redirect + `"],"grant_types":["authorization_code","refresh_token"],"token_endpoint_auth_method":"none","response_types":["code"],"scope":"mcp","application_type":"native"}`
	do("POST", "/oauth/register", strings.Replace(reg, "127.0.0.1", "external.test", 1), nil, 400)
	client := field(do("POST", "/oauth/register", reg, nil, 201), "client_id")
	verifier := oauth2.GenerateVerifier()
	q := url.Values{"client_id": {client}, "redirect_uri": {redirect}, "state": {"xyz"}, "response_type": {"code"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}, "resource": {base + "/mcp"}}
	do("GET", "/oauth/authorize?"+q.Encode(), "", nil, 400)
	q.Set("code_challenge_method", "S256")
	q.Set("scope", "mcp")
	do("GET", "/oauth/authorize?"+q.Encode(), "", nil, 302)
	q.Set("resource", base+"/api")
	do("GET", "/oauth/authorize?"+q.Encode(), "", nil, 400)
	q.Set("resource", base+"/")
	login := func() *http.Cookie {
		t.Helper()
		start := do("GET", "/oauth/authorize?"+q.Encode(), "", nil, 302)
		loc, _ := start.Result().Location()
		flow := a.oidc.pending[loc.Query().Get("state")]
		if flow.oauth == "" {
			t.Fatal("missing upstream binding")
		}
		w := httptest.NewRecorder()
		if !a.finishOAuth(w, httptest.NewRequest("GET", base+oidcCallback, nil), flow.oauth, Credential{ID: "oidc:user", Role: "reader"}, time.Now().Add(time.Minute)) {
			t.Fatal("finish")
		}
		return w.Result().Cookies()[0]
	}
	cookie := login()
	do("GET", "/oauth/consent", "", nil, 403)
	page := do("GET", "/oauth/consent", "", cookie, 200)
	if page.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("consent form must preserve Origin")
	}
	if !strings.Contains(page.Body.String(), `value="allow">允许</button>`) || !strings.Contains(page.Body.String(), `value="deny">拒绝</button>`) {
		t.Fatal("unexpected consent button labels")
	}
	csrfField := regexp.MustCompile(`name="csrf" value="([a-z0-9]+)"`)
	csrf := csrfField.FindStringSubmatch(page.Body.String())
	if len(csrf) != 2 {
		t.Fatal("missing csrf")
	}
	do("POST", "/oauth/consent", "action=allow", cookie, 403)
	consent := "action=allow&csrf=" + csrf[1]
	for _, origin := range []string{"null", "", "https://other.test"} {
		req := httptest.NewRequest("POST", base+"/oauth/consent", strings.NewReader(consent))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != 403 || out.Body.Len() == 0 || !strings.HasPrefix(out.Header().Get("Content-Type"), "text/plain") {
			t.Fatal("invalid origin must produce readable error")
		}
	}
	res := do("POST", "/oauth/consent", consent, cookie, 303)
	if res.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("callback referrer")
	}
	do("POST", "/oauth/consent", consent, cookie, 403)
	cb, _ := res.Result().Location()
	if cb.Query().Get("state") != "xyz" {
		t.Fatal("state")
	}
	p := url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "redirect_uri": {redirect}, "code": {cb.Query().Get("code")}}
	do("POST", "/oauth/token", p.Encode(), nil, 400)
	p.Set("code_verifier", verifier)
	p.Set("resource", "https://other.test/")
	do("POST", "/oauth/token", p.Encode(), nil, 400)
	p.Set("resource", base+"/")
	tok := do("POST", "/oauth/token", p.Encode(), nil, 200)
	do("POST", "/oauth/token", p.Encode(), nil, 400)
	access := field(tok, "access_token")
	if c, ok := a.oauthBearer(access); !ok || c.Role != "reader" {
		t.Fatal("access")
	}
	refresh := url.Values{"client_id": {client}, "grant_type": {"refresh_token"}, "refresh_token": {field(tok, "refresh_token")}}
	refresh.Set("resource", base+"/")
	renewed := do("POST", "/oauth/token", refresh.Encode(), nil, 200)
	do("POST", "/oauth/token", refresh.Encode(), nil, 400)
	if _, ok := a.oauthBearer(access); ok {
		t.Fatal("old access")
	}
	if _, ok := a.oauthBearer(field(renewed, "access_token")); !ok {
		t.Fatal("new access")
	}

	// Manual delivery uses the same authorization request and PKCE binding.
	for _, action := range []string{"allow", "deny"} {
		cookie := login()
		page := do("GET", "/oauth/consent", "", cookie, 200)
		csrf := csrfField.FindStringSubmatch(page.Body.String())
		if len(csrf) != 2 {
			t.Fatal("missing manual consent csrf")
		}
		form := url.Values{"action": {action}, "csrf": {csrf[1]}, "delivery": {"invalid"}}
		do("POST", "/oauth/consent", form.Encode(), cookie, 400)
		form.Set("delivery", "manual")
		result := do("POST", "/oauth/consent", form.Encode(), cookie, 200)
		do("POST", "/oauth/consent", form.Encode(), cookie, 403)
		headers := result.Header()
		if headers.Get("Location") != "" || headers.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(headers.Get("Cache-Control"), "no-store") {
			t.Fatal("manual result should be private and never redirect")
		}
		body := result.Body.String()
		if action == "deny" {
			if strings.Contains(body, "code=") {
				t.Fatal("manual denial exposed a code")
			}
			continue
		}
		nonce := regexp.MustCompile(`script-src 'nonce-([^']+)'`).FindStringSubmatch(headers.Get("Content-Security-Policy"))
		if len(nonce) != 2 || !strings.Contains(body, `<script nonce="`+nonce[1]+`"`) {
			t.Fatal("manual page missing matching CSP nonce")
		}
		textarea := regexp.MustCompile(`<textarea[^>]*\bid="callback"[^>]*>([^<]+)</textarea>`).FindStringSubmatch(body)
		if len(textarea) != 2 || !strings.Contains(textarea[1], "&amp;") {
			t.Fatal("expected HTML-escaped callback in textarea")
		}
		callback, err := url.Parse(html.UnescapeString(strings.TrimSpace(textarea[1])))
		if err != nil || callback.Query().Get("state") != "xyz" || callback.Query().Get("code") == "" {
			t.Fatal("invalid manual callback parameters")
		}
		code := callback.Query().Get("code")
		callback.RawQuery = ""
		if callback.String() != redirect {
			t.Fatal("manual callback changed redirect URI")
		}
		p.Set("code", code)
		p.Set("code_verifier", oauth2.GenerateVerifier())
		do("POST", "/oauth/token", p.Encode(), nil, 400)
		p.Set("code_verifier", verifier)
		token := do("POST", "/oauth/token", p.Encode(), nil, 200)
		if cred, ok := a.oauthBearer(field(token, "access_token")); !ok || cred.Role != "reader" {
			t.Fatal("manual callback did not issue a reader token")
		}
		do("POST", "/oauth/token", p.Encode(), nil, 400)
	}
}
