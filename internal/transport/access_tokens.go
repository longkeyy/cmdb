package transport

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"devops.local/cmdb/internal/core"
)

const tokenEndpoint = "/api/v1/auth/tokens"
const managedPrefix = "cmdb_mcp_"

type tokenInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}
type tokenRecord struct {
	tokenInfo
	Hash string `json:"sha256"`
}
type tokenEvent struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	ID     string    `json:"id"`
}
type tokenStore struct {
	Version int           `json:"version"`
	Tokens  []tokenRecord `json:"tokens"`
	Audit   []tokenEvent  `json:"audit"`
}

func (a *Auth) managedPath() string { return filepath.Join(filepath.Dir(a.Path), "mcp-tokens.json") }

// Single service process owns the auth directory. Hold tokenMu across read-modify-write.
func (a *Auth) loadManaged(now time.Time) (*tokenStore, error) {
	path := a.managedPath()
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return &tokenStore{Version: 1, Audit: []tokenEvent{}}, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("unsafe token file")
	}
	b, err := os.ReadFile(path)
	var db tokenStore
	if err != nil || json.Unmarshal(b, &db) != nil || db.Version != 1 {
		return nil, errors.New("invalid token file")
	}
	for i := range db.Tokens {
		t := &db.Tokens[i]
		if t.Status != "revoked" && t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
			t.Status = "expired"
		}
	}
	return &db, nil
}
func (a *Auth) persistManaged(db *tokenStore, event tokenEvent) bool {
	db.Audit = append([]tokenEvent{event}, db.Audit...)
	if len(db.Audit) > 200 {
		db.Audit = db.Audit[:200]
	}
	b, err := json.Marshal(db)
	return err == nil && replacePrivate(a.managedPath(), b) == nil
}

// A managed key is never passed to Auth.Login or accepted as a REST credential.
func (a *Auth) managedBearer(token string) (Credential, bool) {
	if !strings.HasPrefix(token, managedPrefix) || len(token) != len(managedPrefix)+64 {
		return Credential{}, false
	}
	hash := tokenHash(token)
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	now := time.Now().UTC()
	db, err := a.loadManaged(now)
	if err != nil {
		return Credential{}, false
	}
	for i := range db.Tokens {
		t := &db.Tokens[i]
		if t.Status != "active" || (t.Role != "reader" && t.Role != "editor") || subtle.ConstantTimeCompare([]byte(hash), []byte(t.Hash)) != 1 {
			continue
		}
		c := Credential{ID: "mcp:" + t.ID, Role: t.Role}
		t.LastUsedAt = &now
		if !a.persistManaged(db, tokenEvent{now, c.ID, "use", t.ID}) {
			return Credential{}, false
		}
		return c, true
	}
	return Credential{}, false
}

func (a *Auth) serveTokens(w http.ResponseWriter, r *http.Request, s *session) {
	if !s.tokenAdmin() {
		writeResponse(w, core.Failure("FORBIDDEN", "Administrator session required", nil))
		return
	}
	var body map[string]any
	switch r.Method {
	case http.MethodGet:
		if r.URL.Path != tokenEndpoint {
			http.NotFound(w, r)
			return
		}
	case http.MethodPost:
		var err error
		body, err = decodeBody(w, r)
		if err != nil {
			writeResponse(w, core.Failure("INVALID_INPUT", "Expected JSON object", nil))
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeResponse(w, a.manageTokens(s.Credential.ID, r.URL.Path, body))
}

func (a *Auth) manageTokens(actor, path string, body map[string]any) core.Response {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	now := time.Now().UTC()
	failure := core.Failure("STORAGE_ERROR", "Cannot access private MCP token store", nil)
	db, err := a.loadManaged(now)
	if err != nil {
		return failure
	}
	if body == nil {
		items := make([]tokenInfo, 0, len(db.Tokens))
		for _, t := range db.Tokens {
			items = append(items, t.tokenInfo)
		}
		return success(map[string]any{"tokens": items, "audit": db.Audit})
	}
	if path == tokenEndpoint {
		name, _ := body["name"].(string)
		name = strings.TrimSpace(name)
		role, _ := body["role"].(string)
		n, _ := body["days"].(json.Number)
		days, err := n.Int64()
		if len(body) != 3 || name == "" || utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) >= 0 || (role != "reader" && role != "editor") || err != nil || days < 0 || days > 3650 {
			return core.Failure("INVALID_INPUT", "Expected name (1–80 characters), role reader/editor and days 0–3650", nil)
		}
		for _, t := range db.Tokens {
			if t.Status != "revoked" && t.Status != "expired" && strings.EqualFold(t.Name, name) {
				return core.Failure("ALREADY_EXISTS", "Token name already in use", nil)
			}
		}
		raw := managedPrefix + RandomID()
		item := tokenInfo{ID: RandomID()[:32], Name: name, Role: role, Status: "active", CreatedBy: actor, CreatedAt: now}
		if days > 0 {
			expiry := now.AddDate(0, 0, int(days))
			item.ExpiresAt = &expiry
		}
		db.Tokens = append(db.Tokens, tokenRecord{item, tokenHash(raw)})
		if !a.persistManaged(db, tokenEvent{now, actor, "create", item.ID}) {
			return failure
		}
		return success(map[string]any{"token": raw, "item": item})
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(path, tokenEndpoint+"/"), "/")
	for i := range db.Tokens {
		t := &db.Tokens[i]
		if t.ID != id {
			continue
		}
		if len(body) != 0 {
			return core.Failure("INVALID_INPUT", "Expected empty object", nil)
		}
		switch {
		case action == "disable" && t.Status == "active":
			t.Status = "disabled"
		case action == "enable" && t.Status == "disabled":
			t.Status = "active"
		case action == "revoke" && t.Status != "revoked":
			t.Status = "revoked"
			t.Hash = ""
		default:
			return core.Failure("INVALID_INPUT", "Invalid token operation or status", nil)
		}
		if !a.persistManaged(db, tokenEvent{now, actor, action, id}) {
			return failure
		}
		return success(map[string]any{"item": t.tokenInfo})
	}
	return core.Failure("NOT_FOUND", "Token not found", nil)
}
