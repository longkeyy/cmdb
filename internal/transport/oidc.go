package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	oidcLogin    = "/api/v1/auth/oidc/login"
	oidcCallback = "/api/v1/auth/oidc/callback"
	flowCookie   = "__Host-cmdb_oidc"
)

type oidcClient struct {
	issuer, reader, editor, secretFile string
	config                             oauth2.Config
	pending                            map[string]loginFlow
}

type loginFlow struct {
	oauth                    string
	binding, nonce, verifier string
	expires                  time.Time
}

// ConfigureWeb validates static settings only. Provider and secret availability
// must never be prerequisites for local sign-in or machine credentials.
func (a *Auth) ConfigureWeb(diagnostics io.Writer) error {
	public := os.Getenv("CMDB_PUBLIC_URL")
	issuer := os.Getenv("CMDB_OIDC_ISSUER")
	redirect := os.Getenv("CMDB_OIDC_REDIRECT_URL")
	if public != "" {
		u, err := url.Parse(public)
		if err != nil || u.Hostname() == "" || public != "https://"+u.Host {
			return errors.New("CMDB_PUBLIC_URL must be an HTTPS origin without trailing slash")
		}
		a.PublicHost = u.Host
	}
	a.oidc = nil
	if issuer == "" && redirect == "" && os.Getenv("CMDB_OIDC_CLIENT_ID") == "" {
		return nil
	}
	if public == "" {
		if u, err := url.Parse(redirect); err == nil && u.Hostname() != "" && redirect == "https://"+u.Host+oidcCallback {
			public = "https://" + u.Host
			a.PublicHost = u.Host
		}
	}
	i, err := url.Parse(issuer)
	c := &oidcClient{issuer: issuer, reader: os.Getenv("CMDB_OIDC_READER_GROUP"), editor: os.Getenv("CMDB_OIDC_EDITOR_GROUP"), secretFile: os.Getenv("CMDB_OIDC_CLIENT_SECRET_FILE"), pending: make(map[string]loginFlow)}
	c.config = oauth2.Config{ClientID: os.Getenv("CMDB_OIDC_CLIENT_ID"), RedirectURL: redirect, Scopes: []string{oidc.ScopeOpenID, "groups"}}
	if public == "" || err != nil || i.Scheme != "https" || i.Host == "" || i.User != nil || i.RawQuery != "" || i.Fragment != "" || redirect != public+oidcCallback || c.config.ClientID == "" || c.secretFile == "" || c.reader == "" && c.editor == "" {
		fmt.Fprintln(diagnostics, "Warning: invalid CMDB_OIDC configuration, OIDC login disabled")
		return nil
	}
	a.oidc = c
	return nil
}

func (a *Auth) handleOIDC(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if !a.oidcFlow(ctx, w, r) {
		http.Redirect(w, r, "/?oidc=error", http.StatusSeeOther)
	}
}

func (a *Auth) oidcFlow(ctx context.Context, w http.ResponseWriter, r *http.Request) bool {
	c := a.oidc
	q := r.URL.Query()
	state := q.Get("state")
	var f loginFlow
	callback := r.URL.Path == oidcCallback
	cookie := &http.Cookie{Name: flowCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 300}
	if callback {
		browser, err := r.Cookie(flowCookie)
		if err != nil {
			return false
		}
		a.mu.Lock()
		f = c.pending[state]
		valid := time.Now().Before(f.expires) && f.binding == browser.Value
		if valid {
			delete(c.pending, state)
		}
		a.mu.Unlock()
		if !valid {
			return false
		}
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
		if q.Get("code") == "" || q.Get("error") != "" {
			return false
		}
	}
	p, err := oidc.NewProvider(ctx, c.issuer)
	if err != nil {
		return false
	}
	cfg := c.config
	cfg.Endpoint = p.Endpoint()
	cfg.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
	if !callback {
		state = RandomID()
		f = loginFlow{oauthPendingID(r), RandomID(), RandomID(), oauth2.GenerateVerifier(), time.Now().Add(5 * time.Minute)}
		a.mu.Lock()
		for k, v := range c.pending {
			if time.Now().After(v.expires) {
				delete(c.pending, k)
			}
		}
		if len(c.pending) >= 1024 {
			a.mu.Unlock()
			return false
		}
		c.pending[state] = f
		a.mu.Unlock()
		cookie.Value = f.binding
		http.SetCookie(w, cookie)
		http.Redirect(w, r, cfg.AuthCodeURL(state, oidc.Nonce(f.nonce), oauth2.S256ChallengeOption(f.verifier)), http.StatusFound)
		return true
	}
	cfg.ClientSecret, err = ReadToken(c.secretFile)
	if err != nil {
		return false
	}
	token, err := cfg.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.verifier))
	if err != nil {
		return false
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := p.VerifierContext(ctx, &oidc.Config{ClientID: cfg.ClientID}).Verify(ctx, raw)
	if err != nil || id.Subject == "" || id.Nonce != f.nonce {
		return false
	}
	info, err := p.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil || info.Subject != id.Subject {
		return false
	}
	var claims struct {
		Groups []string `json:"groups"`
	}
	if info.Claims(&claims) != nil {
		return false
	}
	role := c.role(claims.Groups)
	if role == "" {
		return false
	}
	expiry := time.Now().Add(time.Hour)
	if id.Expiry.Before(expiry) {
		expiry = id.Expiry
	}
	cred := Credential{ID: "oidc:" + id.Subject, Role: role}
	if f.oauth != "" {
		return a.finishOAuth(w, r, f.oauth, cred, expiry)
	}
	if !a.issueSession(w, r, session{OIDC: true, Credential: cred, CSRF: RandomID(), Expires: expiry}).OK {
		return false
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return true
}
func (c *oidcClient) role(groups []string) string {
	if c.editor != "" && slices.Contains(groups, c.editor) {
		return "editor"
	}
	if c.reader != "" && slices.Contains(groups, c.reader) {
		return "reader"
	}
	return ""
}
