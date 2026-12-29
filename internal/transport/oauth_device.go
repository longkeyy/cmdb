package transport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"
const deviceClient = "cmdb-cli"
const deviceInterval = 5 * time.Second

type deviceRequest struct {
	code          string
	expires, next time.Time
	interval      time.Duration
	decision      string
	grant         nativeGrant
}

func (o *oauthState) issueDevice(w http.ResponseWriter, r *http.Request, base string) {
	if r.ParseForm() != nil || !validTarget(r.PostForm, base) || r.PostForm.Get("client_id") != deviceClient {
		oauthError(w, "invalid_request")
		return
	}
	o.mu.Lock()
	o.prepare()
	if len(o.devices) >= 512 || len(o.grants) >= 8192 {
		o.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	secret := RandomID()
	code := strings.ToUpper(RandomID()[:12])
	code = code[:4] + "-" + code[4:8] + "-" + code[8:]
	o.devices[tokenHash(secret)] = &deviceRequest{code: code, expires: time.Now().Add(5 * time.Minute), interval: deviceInterval}
	o.mu.Unlock()
	oauthJSON(w, 200, map[string]any{"device_code": secret, "user_code": code, "verification_uri": base + "/oauth/device", "interval": 5, "expires_in": 300})
}

const devicePage = `<!doctype html><html lang="zh"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>CMDB · 设备授权</title>
<style>body{font:16px/1.65 system-ui;color:#173b3f;background:#f1f4f7}main{max-width:28rem;margin:9vh auto;background:white;padding:2rem;border-radius:16px}input,button{font:inherit;border-radius:7px;padding:.7rem;box-sizing:border-box;width:100%;margin-top:.7rem}input{border:1px solid #769394;text-transform:uppercase}button{background:#176a71;color:white;border:0;cursor:pointer}</style>
<main><strong>CMDB / MCP</strong><h1>设备授权</h1><p>只输入你本人在终端发起登录时看到的代码。请勿使用他人发来的代码。</p>
<form method="post" action="/oauth/device"><label>设备代码<input name="user_code" placeholder="XXXX-XXXX-XXXX" required maxlength="16" autocomplete="off" autocapitalize="characters"></label><button>继续登录</button></form></main></html>`

func (a *Auth) verifyDevice(w http.ResponseWriter, r *http.Request, base string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	if r.Method == "GET" {
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, devicePage)
		return
	}
	if r.Header.Get("Origin") != base || r.ParseForm() != nil || len(r.PostForm["user_code"]) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	code := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("user_code")))
	o := &a.oauth
	o.mu.Lock()
	o.prepare()
	now := time.Now()
	if !now.Before(o.attemptReset) {
		o.attemptReset = now.Add(time.Minute)
		o.attempts = 0
	}
	o.attempts++
	if o.attempts > 60 {
		o.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	id := ""
	for key, d := range o.devices {
		if d.code == code && code != "" {
			id = RandomID()
			o.grants["pending:"+id] = nativeGrant{client: deviceClient, deviceKey: key, userCode: code, expires: d.expires}
			d.code = ""
			break
		}
	}
	o.mu.Unlock()
	if id == "" {
		http.Error(w, "代码无效、已使用或已过期。请在终端重新获取。", 400)
		return
	}
	r = r.Clone(context.WithValue(r.Context(), pendingContextKey{}, id))
	r.URL.RawQuery = ""
	a.handleOIDC(w, r)
}

// Called with the OAuth mutex held. Consume a decision exactly once.
func (o *oauthState) pollDevice(key string) (nativeGrant, string) {
	d := o.devices[key]
	if d == nil {
		return nativeGrant{}, "expired_token"
	}
	now := time.Now()
	if now.Before(d.next) {
		d.interval += deviceInterval
		d.next = now.Add(d.interval)
		return nativeGrant{}, "slow_down"
	}
	d.next = now.Add(d.interval)
	if d.decision == "" {
		return nativeGrant{}, "authorization_pending"
	}
	delete(o.devices, key)
	if d.decision != "allow" {
		return nativeGrant{}, "access_denied"
	}
	return d.grant, ""
}
