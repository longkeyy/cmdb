package transport

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// This small, single-instance authorization server deliberately keeps grants
// in memory. Restarting it invalidates all delegated access. No upstream
// token is accepted by MCP or returned to a native application.
type oauthState struct {
	mu           sync.Mutex
	devices      map[string]*deviceRequest
	attempts     int
	attemptReset time.Time
	clients      map[string]nativeClient
	grants       map[string]nativeGrant
}
type nativeClient struct {
	name, redirect string
	expires        time.Time
}
type nativeGrant struct {
	deviceKey, userCode                       string
	client, challenge, state, csrf, accessKey string
	principal                                 Credential
	expires, deadline                         time.Time
}
type pendingContextKey struct{}

func oauthPendingID(r *http.Request) string {
	id, _ := r.Context().Value(pendingContextKey{}).(string)
	return id
}

const consentCookie = "__Host-cmdb_consent"

func (o *oauthState) prepare() {
	if o.clients == nil {
		o.devices = make(map[string]*deviceRequest)
		o.clients = make(map[string]nativeClient)
		o.grants = make(map[string]nativeGrant)
	}
	now := time.Now()
	for k, d := range o.devices {
		if !now.Before(d.expires) {
			delete(o.devices, k)
		}
	}
	for k, c := range o.clients {
		if !now.Before(c.expires) {
			delete(o.clients, k)
		}
	}
	for k, g := range o.grants {
		if !now.Before(g.expires) {
			delete(o.grants, k)
		}
	}
}

func (a *Auth) oauthBearer(token string) (Credential, bool) {
	o := &a.oauth
	o.mu.Lock()
	defer o.mu.Unlock()
	g, ok := o.grants["access:"+tokenHash(token)]
	return g.principal, ok && time.Now().Before(g.expires) && a.oidc != nil
}

func oauthJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func oauthError(w http.ResponseWriter, code string) {
	oauthJSON(w, 400, map[string]string{"error": code})
}

func (a *Auth) serveOAuth(w http.ResponseWriter, r *http.Request) bool {
	base := "https://" + a.PublicHost
	path := r.URL.Path
	method := "GET"
	switch path {
	case "/oauth/register", "/oauth/token", "/oauth/device/code":
		method = "POST"
	case "/oauth/consent", "/oauth/device":
		if r.Method == "POST" {
			method = "POST"
		}
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/oauth/authorize":
	default:
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != method {
		w.Header().Set("Allow", method)
		w.WriteHeader(405)
		return true
	}
	if path != "/oauth/consent" && method == "POST" && r.Header.Get("Origin") != "" && r.Header.Get("Origin") != base {
		w.WriteHeader(403)
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	switch path {
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
		oauthJSON(w, 200, map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}, "scopes_supported": []string{"mcp"}, "bearer_methods_supported": []string{"header"}})
	case "/.well-known/oauth-authorization-server":
		oauthJSON(w, 200, map[string]any{"issuer": base, "device_authorization_endpoint": base + "/oauth/device/code", "authorization_endpoint": base + "/oauth/authorize", "registration_endpoint": base + "/oauth/register", "token_endpoint": base + "/oauth/token", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token", deviceGrant}, "scopes_supported": []string{"mcp"}, "token_endpoint_auth_methods_supported": []string{"none"}, "code_challenge_methods_supported": []string{"S256"}})
	case "/oauth/device/code":
		a.oauth.issueDevice(w, r, base)
	case "/oauth/device":
		a.verifyDevice(w, r, base)
	case "/oauth/register":
		a.oauth.register(w, r)
	case "/oauth/authorize":
		a.startOAuth(w, r, base)
	case "/oauth/consent":
		a.oauth.consent(w, r, base)
	case "/oauth/token":
		a.oauth.exchange(w, r, base)
	}
	return true
}

var callbackPattern = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1|\[::1\]):[0-9]{1,5}/callback(/[A-Za-z0-9_~-]+)?$`)
var challengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (o *oauthState) register(w http.ResponseWriter, r *http.Request) {
	var d struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
		Scope     string   `json:"scope"`
	}
	if json.NewDecoder(r.Body).Decode(&d) != nil || len(d.Name) > 128 || len(d.Redirects) != 1 || !callbackPattern.MatchString(d.Redirects[0]) || d.Method != "none" || (d.Scope != "" && d.Scope != "mcp") {
		oauthError(w, "invalid_client_metadata")
		return
	}
	u, err := url.Parse(d.Redirects[0])
	if err != nil {
		oauthError(w, "invalid_redirect_uri")
		return
	}
	port, _ := strconv.Atoi(u.Port())
	if port < 1024 || port > 65535 {
		oauthError(w, "invalid_redirect_uri")
		return
	}
	id := RandomID()
	o.mu.Lock()
	o.prepare()
	if len(o.clients) >= 4096 {
		o.mu.Unlock()
		w.WriteHeader(429)
		return
	}
	o.clients[id] = nativeClient{d.Name, d.Redirects[0], time.Now().Add(24 * time.Hour)}
	o.mu.Unlock()
	oauthJSON(w, 201, map[string]any{"client_id": id, "client_name": d.Name, "redirect_uris": d.Redirects, "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none", "scope": "mcp"})
}

func (a *Auth) startOAuth(w http.ResponseWriter, r *http.Request, base string) {
	q := r.URL.Query()
	if len(r.URL.RawQuery) > 4096 || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || !challengePattern.MatchString(q.Get("code_challenge")) || q.Get("state") == "" || !validTarget(q, base) {
		oauthError(w, "invalid_request")
		return
	}
	o := &a.oauth
	o.mu.Lock()
	o.prepare()
	client := q.Get("client_id")
	c, ok := o.clients[client]
	if !ok || c.redirect != q.Get("redirect_uri") || len(o.grants) >= 8192 {
		o.mu.Unlock()
		oauthError(w, "invalid_request")
		return
	}
	id := RandomID()
	o.grants["pending:"+id] = nativeGrant{client: client, challenge: q.Get("code_challenge"), state: q.Get("state"), expires: time.Now().Add(5 * time.Minute)}
	o.mu.Unlock()
	// Never forward user-supplied query parameters into the upstream OIDC flow.
	r = r.Clone(context.WithValue(r.Context(), pendingContextKey{}, id))
	r.URL.RawQuery = ""
	a.handleOIDC(w, r)
}

func validTarget(q url.Values, base string) bool {
	for _, values := range q {
		if len(values) != 1 {
			return false
		}
	}
	// Some Codex clients send the issuer root as the resource. Both exact
	// aliases grant access only to /mcp, never to the Web or REST routes.
	resource := q.Get("resource")
	return (q.Get("scope") == "" || q.Get("scope") == "mcp") &&
		(resource == "" || resource == base+"/" || resource == base+"/mcp")
}

// Called only after validating the upstream state, browser cookie, ID token,
// nonce and group membership. Do not issue a web session to this client.
func (a *Auth) finishOAuth(w http.ResponseWriter, r *http.Request, id string, cred Credential, expiry time.Time) bool {
	o := &a.oauth
	o.mu.Lock()
	o.prepare()
	g, ok := o.grants["pending:"+id]
	delete(o.grants, "pending:"+id)
	if !ok || !expiry.After(time.Now()) {
		o.mu.Unlock()
		return false
	}
	g.principal = cred
	g.csrf = RandomID()
	g.deadline = time.Now().Add(time.Hour)
	if expiry.Before(g.expires) {
		g.expires = expiry
	}
	cookie := RandomID()
	o.grants["consent:"+tokenHash(cookie)] = g
	o.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: consentCookie, Value: cookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 300})
	http.Redirect(w, r, "/oauth/consent", 303)
	return true
}

var approval = template.Must(template.New("approval").Parse(`<!doctype html><html lang="zh"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>CMDB · MCP 授权</title>
<style>body{font:16px/1.65 system-ui;color:#173b3f;background:#f1f4f7}main{max-width:32rem;margin:9vh auto;background:white;padding:2rem;border-radius:16px;overflow-wrap:anywhere}fieldset{border:0;padding:0;margin:1rem 0}legend{font-weight:600}label{display:block;cursor:pointer;padding:.45rem 0}label small{display:block;margin-left:1.6rem}input{accent-color:#176a71}.actions{display:flex;gap:1em}button{box-sizing:border-box;width:6rem;padding:.8rem .5rem;border:0;border-radius:7px;font:inherit;cursor:pointer}button:last-child{background:#176a71;color:white}small{color:#475f63}</style>
<main><strong>CMDB / MCP</strong><h1>允许应用访问资产？</h1>
{{if .UserCode}}<p>请确认终端显示的设备代码为 <strong>{{.UserCode}}</strong>。任何人都能使用公开客户端标识发起登录。</p>{{else}}<p>应用自报名称 <bdi>{{.Name}}</bdi></p><small>{{.Redirect}}</small>{{end}}
<p>授权后，该应用可{{if eq .Role "editor"}}读取、修改和删除{{else}}读取{{end}}全库资产。授权最长有效 1 小时。</p>
{{if .UserCode}}<p>仅允许你本人正在操作的终端访问。若代码由他人提供，请拒绝。</p>{{else}}<p>仅允许你本人刚刚发起的登录。请勿将授权链接或回调地址发送给他人。</p>{{end}}
<form method="post" action="/oauth/consent"><input type="hidden" name="csrf" value="{{.CSRF}}">
{{if not .UserCode}}<fieldset><legend>授权方式</legend>
<label><input type="radio" name="delivery" value="redirect" checked> 本机授权<small>自动返回这台设备上的客户端</small></label>
<label><input type="radio" name="delivery" value="manual"> 远程终端授权<small>将回调地址复制到发起登录的 SSH 终端</small></label>
</fieldset>{{end}}
<div class="actions"><button name="action" value="deny">拒绝</button><button name="action" value="allow">允许</button></div></form></main></html>`))

func (o *oauthState) consent(w http.ResponseWriter, r *http.Request, base string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	cookie, err := r.Cookie(consentCookie)
	if err != nil {
		http.Error(w, "授权请求无效或已过期。请关闭此页，在终端重新发起登录。", http.StatusForbidden)
		return
	}
	if r.Method == "POST" && (r.Header.Get("Origin") != base || r.ParseForm() != nil) {
		http.Error(w, "授权请求无效或已过期。请关闭此页，在终端重新发起登录。", http.StatusForbidden)
		return
	}
	key := "consent:" + tokenHash(cookie.Value)
	o.mu.Lock()
	o.prepare()
	g, ok := o.grants[key]
	c, registered := o.clients[g.client]
	if !ok || (!registered && g.deviceKey == "") {
		o.mu.Unlock()
		http.Error(w, "授权请求无效或已过期。请关闭此页，在终端重新发起登录。", http.StatusForbidden)
		return
	}
	if r.Method == "GET" {
		o.mu.Unlock()
		// no-referrer makes browsers send Origin: null on the form POST.
		// Preserve the same-origin check without leaking the URL to loopback.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		approval.Execute(w, map[string]string{"UserCode": g.userCode, "Name": c.name, "Redirect": c.redirect, "Role": g.principal.Role, "CSRF": g.csrf})
		return
	}
	if r.PostForm.Get("csrf") != g.csrf {
		o.mu.Unlock()
		http.Error(w, "授权请求无效或已过期。请关闭此页，在终端重新发起登录。", http.StatusForbidden)
		return
	}
	delivery := r.PostForm.Get("delivery")
	if len(r.PostForm["delivery"]) > 1 || (delivery != "" && (g.deviceKey != "" || delivery != "redirect" && delivery != "manual")) {
		o.mu.Unlock()
		http.Error(w, "授权方式无效", http.StatusBadRequest)
		return
	}
	delete(o.grants, key)
	if g.deviceKey != "" {
		d := o.devices[g.deviceKey]
		if d == nil || d.decision != "" {
			o.mu.Unlock()
			http.Error(w, "代码已过期", 400)
			return
		}
		allowed := r.PostForm.Get("action") == "allow"
		d.decision = "deny"
		if allowed {
			d.decision = "allow"
			d.grant = nativeGrant{client: deviceClient, principal: g.principal, deadline: g.deadline}
		}
		o.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: consentCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if allowed {
			w.Write([]byte("已允许，请返回终端。"))
		} else {
			w.Write([]byte("已拒绝设备授权。"))
		}
		return
	}
	q := url.Values{"state": {g.state}}
	if r.PostForm.Get("action") == "allow" {
		code := RandomID()
		g.expires = time.Now().Add(time.Minute)
		o.grants["code:"+tokenHash(code)] = g
		q.Set("code", code)
	} else {
		q.Set("error", "access_denied")
	}
	o.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: consentCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	callback := c.redirect + "?" + q.Encode()
	if delivery == "manual" {
		renderManualCallback(w, callback, g.expires, q.Has("code"))
		return
	}
	http.Redirect(w, r, callback, http.StatusSeeOther)
}

func (o *oauthState) exchange(w http.ResponseWriter, r *http.Request, base string) {
	if r.ParseForm() != nil || !validTarget(r.PostForm, base) {
		oauthError(w, "invalid_request")
		return
	}
	p := r.PostForm
	var key string
	switch p.Get("grant_type") {
	case deviceGrant:
		if p.Get("client_id") != deviceClient || p.Get("device_code") == "" {
			oauthError(w, "invalid_request")
			return
		}
	case "authorization_code":
		key = "code:" + tokenHash(p.Get("code"))
	case "refresh_token":
		key = "refresh:" + tokenHash(p.Get("refresh_token"))
	default:
		oauthError(w, "unsupported_grant_type")
		return
	}
	o.mu.Lock()
	o.prepare()
	g, ok := o.grants[key]
	if p.Get("grant_type") == deviceGrant {
		var problem string
		g, problem = o.pollDevice(tokenHash(p.Get("device_code")))
		if problem != "" {
			o.mu.Unlock()
			oauthError(w, problem)
			return
		}
		ok = true
	}
	c, registered := o.clients[g.client]
	if !ok || (!registered && g.client != deviceClient) || p.Get("client_id") != g.client || !time.Now().Before(g.deadline) {
		o.mu.Unlock()
		oauthError(w, "invalid_grant")
		return
	}
	if p.Get("grant_type") == "authorization_code" {
		v := p.Get("code_verifier")
		if p.Get("redirect_uri") != c.redirect || !verifierPattern.MatchString(v) || oauth2.S256ChallengeFromVerifier(v) != g.challenge {
			o.mu.Unlock()
			oauthError(w, "invalid_grant")
			return
		}
	}
	delete(o.grants, key)
	access, refresh := RandomID(), RandomID()
	g.expires = time.Now().Add(10 * time.Minute)
	if g.deadline.Before(g.expires) {
		g.expires = g.deadline
	}
	seconds := int(time.Until(g.expires).Round(time.Second) / time.Second)
	delete(o.grants, g.accessKey)
	g.accessKey = "access:" + tokenHash(access)
	o.grants[g.accessKey] = g
	g.expires = g.deadline
	o.grants["refresh:"+tokenHash(refresh)] = g
	o.mu.Unlock()
	oauthJSON(w, 200, map[string]any{"token_type": "Bearer", "access_token": access, "refresh_token": refresh, "expires_in": seconds, "scope": "mcp"})
}
