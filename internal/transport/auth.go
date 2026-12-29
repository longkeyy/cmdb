package transport

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"devops.local/cmdb/internal/core"
)

const sessionCookie = "cmdb_session"

type Credential struct {
	ID   string `json:"principal_id"`
	Role string `json:"role"`
	Hash string `json:"token_sha256"`
}
type credentialFile struct {
	Version     int          `json:"version"`
	Credentials []Credential `json:"credentials"`
}
type session struct {
	OIDC       bool
	Credential Credential
	CSRF       string
	Expires    time.Time
}
type Auth struct {
	oauth      oauthState
	tokenMu    sync.Mutex
	PublicHost string
	oidc       *oidcClient
	Path       string
	mu         sync.Mutex
	sessions   map[string]session
}

func RandomID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("system random source unavailable")
	}
	return hex.EncodeToString(b)
}
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func DefaultAuthDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(".", ".cmdb-auth")
	}
	return filepath.Join(dir, "cmdb")
}

// InitCredentials writes verification hashes separately from private client tokens.
// Existing files are never overwritten by initialization.
func InitCredentials(dir string) (map[string]string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	paths := map[string]string{}
	for _, name := range []string{"editor.token", "reader.token", "credentials.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil || !os.IsNotExist(err) {
			return nil, errors.New("credential initialization requires absent target files")
		}
	}
	cfg := credentialFile{Version: 1}
	for _, role := range []string{"editor", "reader"} {
		token := RandomID()
		path := filepath.Join(dir, role+".token")
		if err := writePrivateExclusive(path, []byte(token+"\n")); err != nil {
			return nil, err
		}
		paths[role] = path
		cfg.Credentials = append(cfg.Credentials, Credential{ID: "local-" + role, Role: role, Hash: tokenHash(token)})
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	path := filepath.Join(dir, "credentials.json")
	if err := writePrivateExclusive(path, append(b, '\n')); err != nil {
		return nil, err
	}
	paths["credentials"] = path
	return paths, nil
}

// RotateCredential preserves the principal ID, replaces its token and immediately
// invalidates associated browser sessions on their next authenticated request.
func RotateCredential(dir, role string) (map[string]string, error) {
	if role != "reader" && role != "editor" {
		return nil, errors.New("role must be reader or editor")
	}
	path := filepath.Join(dir, "credentials.json")
	a, err := NewAuth(path)
	if err != nil {
		return nil, err
	}
	list, err := a.credentials()
	if err != nil {
		return nil, err
	}
	found := false
	token := RandomID()
	for i, c := range list {
		if c.Role == role {
			if found {
				return nil, errors.New("rotation by role requires a unique principal")
			}
			found = true
			list[i].Hash = tokenHash(token)
		}
	}
	if !found {
		return nil, errors.New("credential role not found")
	}
	clientPath := filepath.Join(dir, role+".token")
	if _, err := ReadToken(clientPath); err != nil {
		return nil, err
	}
	if err := replacePrivate(clientPath, []byte(token+"\n")); err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(credentialFile{Version: 1, Credentials: list}, "", "  ")
	if err := replacePrivate(path, append(b, '\n')); err != nil {
		return nil, err
	}
	return map[string]string{"credentials": path, role: clientPath}, nil
}
func replacePrivate(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".cmdb-credential-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writePrivateExclusive(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}

func NewAuth(path string) (*Auth, error) {
	a := &Auth{Path: path, sessions: map[string]session{}}
	_, err := a.credentials()
	return a, err
}
func (a *Auth) credentials() ([]Credential, error) {
	info, err := os.Stat(a.Path)
	if err != nil {
		return nil, fmt.Errorf("read private credential configuration: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("credential configuration must be a regular private file (0600)")
	}
	b, err := os.ReadFile(a.Path)
	if err != nil {
		return nil, err
	}
	var cfg credentialFile
	if json.Unmarshal(b, &cfg) != nil || cfg.Version != 1 || len(cfg.Credentials) == 0 {
		return nil, errors.New("invalid credential configuration")
	}
	ids := map[string]bool{}
	for _, c := range cfg.Credentials {
		if c.ID == "" || ids[c.ID] || (c.Role != "reader" && c.Role != "editor") || len(c.Hash) != 64 {
			return nil, errors.New("invalid credential configuration")
		}
		if _, err := hex.DecodeString(c.Hash); err != nil {
			return nil, errors.New("invalid credential verification hash")
		}
		ids[c.ID] = true
	}
	return cfg.Credentials, nil
}
func (a *Auth) credential(token string) (Credential, bool) {
	list, err := a.credentials()
	if err != nil || token == "" {
		return Credential{}, false
	}
	hash := tokenHash(token)
	for _, c := range list {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(c.Hash)) == 1 {
			return c, true
		}
	}
	return Credential{}, false
}
func (a *Auth) sessionActive(s session) bool {
	if !time.Now().Before(s.Expires) {
		return false
	}
	if s.OIDC {
		return a.oidc != nil
	}
	list, err := a.credentials()
	if err != nil {
		return false
	}
	for _, c := range list {
		if c == s.Credential {
			return true
		}
	}
	return false
}

func (a *Auth) Authenticate(r *http.Request) (core.Principal, *session, bool) {
	if header := r.Header.Get("Authorization"); header != "" {
		if !strings.HasPrefix(header, "Bearer ") {
			return core.Principal{}, nil, false
		}
		token := strings.TrimPrefix(header, "Bearer ")
		c, ok := a.credential(token)
		if !ok && r.URL.Path == "/mcp" {
			if a.oidc != nil {
				c, ok = a.oauthBearer(token)
			}
			if !ok {
				c, ok = a.managedBearer(token)
			}
		}
		if !ok {
			return core.Principal{}, nil, false
		}
		return core.Principal{ID: c.ID, Role: c.Role, Transport: "http"}, nil, true
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return core.Principal{}, nil, false
	}
	a.mu.Lock()
	s, ok := a.sessions[cookie.Value]
	a.mu.Unlock()
	if !ok || !a.sessionActive(s) {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
		return core.Principal{}, nil, false
	}
	return core.Principal{ID: s.Credential.ID, Role: s.Credential.Role, Transport: "http", ClientKind: "ui"}, &s, true
}

func (a *Auth) Login(w http.ResponseWriter, r *http.Request, token string) core.Response {
	c, ok := a.credential(token)
	if !ok {
		return core.Failure("UNAUTHENTICATED", "Invalid credential", nil)
	}
	s := session{Credential: c, CSRF: RandomID(), Expires: time.Now().Add(8 * time.Hour)}
	return a.issueSession(w, r, s)
}
func (a *Auth) issueSession(w http.ResponseWriter, r *http.Request, s session) core.Response {
	id := RandomID()
	a.mu.Lock()
	for key, old := range a.sessions {
		if time.Now().After(old.Expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= 1024 {
		a.mu.Unlock()
		return core.Failure("SERVER_BUSY", "Session limit reached", nil)
	}
	a.sessions[id] = s
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", HttpOnly: true, Secure: r.TLS != nil || a.PublicHost != "", SameSite: http.SameSiteStrictMode, MaxAge: int(time.Until(s.Expires).Round(time.Second) / time.Second)})
	return sessionResponse(s.Credential, &s)
}

// Only the configured OIDC editor group can mint machine credentials.
func (s *session) tokenAdmin() bool {
	return s != nil && s.OIDC && s.Credential.Role == "editor"
}
func sessionResponse(c Credential, s *session) core.Response {
	d := map[string]any{"principal": map[string]any{"id": c.ID, "role": c.Role, "admin": s.tokenAdmin()}, "csrf_token": ""}
	if s != nil {
		d["csrf_token"] = s.CSRF
		d["expires_at"] = s.Expires.UTC().Format(time.RFC3339)
	}
	return core.Response{SchemaVersion: 1, OK: true, Data: d, Meta: map[string]any{"committed": false}}
}
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: r.TLS != nil || a.PublicHost != "", SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

func ReadToken(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("token file must be a regular private file (0600)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", errors.New("empty token file")
	}
	return token, nil
}
