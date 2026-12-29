package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

func TestOAuthDeviceFlow(t *testing.T) {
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
	const client = "cmdb-cli"
	const grant = "urn:ietf:params:oauth:grant-type:device_code"
	for _, action := range []string{"pending", "allow", "deny"} {
		t.Run(action, func(t *testing.T) {
			do := func(method, path string, form url.Values, origin string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(method, base+path, strings.NewReader(form.Encode()))
				if method == "POST" {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				if origin != "" {
					req.Header.Set("Origin", origin)
				}
				if cookie != nil {
					req.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req.WithContext(oidc.ClientContext(req.Context(), provider.Client())))
				if w.Code != status {
					t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
				}
				return w
			}
			field := func(w *httptest.ResponseRecorder, key string) string {
				t.Helper()
				var body map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				value, ok := body[key].(string)
				if !ok || value == "" {
					t.Fatalf("missing %s", key)
				}
				return value
			}
			issued := do("POST", "/oauth/device/code", url.Values{"client_id": {client}, "scope": {"mcp"}}, "", nil, 200)
			if field(issued, "verification_uri") != base+"/oauth/device" {
				t.Fatal("invalid device verification URL")
			}
			var lifetime struct {
				Expires  int `json:"expires_in"`
				Interval int `json:"interval"`
			}
			if err := json.Unmarshal(issued.Body.Bytes(), &lifetime); err != nil || lifetime.Expires <= lifetime.Interval || lifetime.Interval < 0 {
				t.Fatal("invalid device grant lifetime")
			}
			code := field(issued, "device_code")
			userCode := field(issued, "user_code")
			if code == userCode {
				t.Fatal("browser code must differ from device credential")
			}
			poll := func(status int) *httptest.ResponseRecorder {
				t.Helper()
				return do("POST", "/oauth/token", url.Values{"grant_type": {grant}, "client_id": {client}, "device_code": {code}}, "", nil, status)
			}
			if action == "pending" {
				for _, want := range []string{"authorization_pending", "slow_down"} {
					if got := field(poll(400), "error"); got != want {
						t.Fatalf("got %q, want %q", got, want)
					}
				}
				return
			}
			page := do("GET", "/oauth/device", nil, "", nil, 200)
			if !strings.Contains(page.Body.String(), `name="user_code"`) {
				t.Fatal("missing user code input")
			}
			form := url.Values{"user_code": {userCode}}
			do("POST", "/oauth/device", form, "", nil, 403)
			do("POST", "/oauth/device", form, "https://other.test", nil, 403)
			start := do("POST", "/oauth/device", form, base, nil, 302)
			loc, err := start.Result().Location()
			if err != nil {
				t.Fatal(err)
			}
			flow := a.oidc.pending[loc.Query().Get("state")]
			if flow.oauth == "" {
				t.Fatal("missing device login binding")
			}
			w := httptest.NewRecorder()
			if !a.finishOAuth(w, httptest.NewRequest("GET", base+oidcCallback, nil), flow.oauth, Credential{ID: "oidc:user", Role: "reader"}, time.Now().Add(time.Minute)) {
				t.Fatal("finish device login")
			}
			cookies := w.Result().Cookies()
			if len(cookies) == 0 {
				t.Fatal("missing consent cookie")
			}
			consent := do("GET", "/oauth/consent", nil, "", cookies[0], 200)
			csrf := regexp.MustCompile(`name="csrf" value="([a-z0-9]+)"`).FindStringSubmatch(consent.Body.String())
			if len(csrf) != 2 {
				t.Fatal("missing consent csrf")
			}
			decision := url.Values{"action": {action}, "csrf": {csrf[1]}}
			do("POST", "/oauth/consent", decision, base, cookies[0], 200)
			do("POST", "/oauth/consent", decision, base, cookies[0], 403)
			if action == "deny" {
				if got := field(poll(400), "error"); got != "access_denied" {
					t.Fatalf("unexpected denial %q", got)
				}
			} else {
				access := field(poll(200), "access_token")
				if cred, ok := a.oauthBearer(access); !ok || cred.Role != "reader" {
					t.Fatal("device token did not inherit reader role")
				}
			}
			poll(400)
		})
	}
}
