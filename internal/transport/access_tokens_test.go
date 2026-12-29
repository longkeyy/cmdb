package transport

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestManagedTokenLifecycle(t *testing.T) {
	h, _, local := testHTTP(t, &fakeCaller{})
	a := h.options.Auth
	a.PublicHost = "cmdb.test"
	a.oidc = &oidcClient{}
	h.options.AllowedHosts = []string{a.PublicHost}
	w := httptest.NewRecorder()
	a.issueSession(w, httptest.NewRequest("GET", "https://cmdb.test/", nil), session{OIDC: true, Credential: Credential{ID: "oidc:1", Role: "editor"}, CSRF: "csrf", Expires: time.Now().Add(time.Hour)})
	cookie := w.Result().Cookies()[0]
	send := func(action, body, bearer, csrf string, want int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, "https://cmdb.test"+tokenEndpoint+action, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d", method, action, w.Code, want)
		}
		return w.Body.String()
	}
	input := `{"name":"agent","role":"reader","days":30}`
	send("", input, "", "", 403)
	send("", input, local["editor"], "csrf", 403)
	send("", `{"name":"bad","role":"admin","days":0}`, "", "csrf", 400)
	var result struct {
		Data struct {
			Token string
			Item  tokenInfo
		}
	}
	if json.Unmarshal([]byte(send("", input, "", "csrf", 200)), &result) != nil || result.Data.Item.ExpiresAt == nil {
		t.Fatal("create")
	}
	key := result.Data.Token
	prefix := "/" + result.Data.Item.ID + "/"
	bytes, err := os.ReadFile(a.managedPath())
	if err != nil || strings.Contains(string(bytes), key) {
		t.Fatal("unsafe disk storage")
	}
	if _, ok := a.credential(key); ok {
		t.Fatal("key became local credential")
	}
	send("", "", key, "", 401)
	restarted, err := NewAuth(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https://cmdb.test/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	if p, _, ok := restarted.Authenticate(r); !ok || p.Role != "reader" {
		t.Fatal("credential persistence")
	}
	listed := send("", "", "", "", 200)
	if strings.Contains(listed, key) || strings.Contains(listed, tokenHash(key)) || !strings.Contains(listed, "last_used_at") || !strings.Contains(listed, `"action":"use"`) {
		t.Fatal("unsafe list or absent audit")
	}
	for _, action := range []string{"disable", "enable", "revoke"} {
		send(prefix+action, "{}", "", "csrf", 200)
		if _, ok := a.managedBearer(key); ok != (action == "enable") {
			t.Fatal(action)
		}
	}
	send(prefix+"enable", "{}", "", "csrf", 400)
}
func TestManagedTokenExpired(t *testing.T) {
	h, _, _ := testHTTP(t, &fakeCaller{})
	a := h.options.Auth
	exp := time.Now().Add(-time.Hour)
	token := managedPrefix + RandomID()
	db := &tokenStore{Version: 1, Tokens: []tokenRecord{{tokenInfo{ID: "expired", Role: "editor", Status: "active", ExpiresAt: &exp}, tokenHash(token)}}}
	if !a.persistManaged(db, tokenEvent{}) {
		t.Fatal("write failed")
	}
	if _, ok := a.managedBearer(token); ok {
		t.Fatal("expired token accepted")
	}
}
