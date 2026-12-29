package transport

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"

	"devops.local/cmdb/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const MaxBodyBytes = 2 << 20

type HTTPOptions struct {
	Caller         core.Caller
	Auth           *Auth
	LocalPrincipal core.Principal
	UI             http.Handler
	AllowedHosts   []string
}
type HTTPServer struct {
	options  HTTPOptions
	draining atomic.Bool
}

func NewHTTP(options HTTPOptions) *HTTPServer { return &HTTPServer{options: options} }
func (s *HTTPServer) Drain()                  { s.draining.Store(true) }

func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	if !s.validHost(r.Host) {
		writeResponse(w, core.Failure("FORBIDDEN", "Unrecognized Host header", nil))
		return
	}
	a := s.options.Auth
	public := a != nil && a.PublicHost != "" && strings.EqualFold(r.Host, a.PublicHost)
	if public && a.oidc != nil && a.serveOAuth(w, r) {
		return
	}
	if r.URL.Path == oidcCallback && r.Method == "GET" && public && a.oidc != nil {
		a.handleOIDC(w, r)
		return
	}
	if !sameOrigin(r, public) {
		writeResponse(w, core.Failure("FORBIDDEN", "Cross-origin requests are not allowed", nil))
		return
	}
	if r.URL.Path == "/healthz" {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		writeResponse(w, success(map[string]any{"status": "alive"}))
		return
	}
	if r.URL.Path == "/readyz" {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		if s.draining.Load() {
			writeResponse(w, core.Failure("SERVER_DRAINING", "Server is draining", nil))
		} else {
			writeResponse(w, success(map[string]any{"status": "ready"}))
		}
		return
	}
	if r.Method == "GET" && r.URL.Path == "/api/v1/auth/methods" {
		writeResponse(w, success(map[string]bool{"oidc": public && a.oidc != nil}))
		return
	}
	if r.Method == "GET" && r.URL.Path == oidcLogin && public && a.oidc != nil {
		a.handleOIDC(w, r)
		return
	}
	if r.URL.Path == "/api/v1/auth/login" {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if s.options.Auth == nil {
			writeResponse(w, core.Failure("UNSUPPORTED_OPERATION", "Authentication is disabled for local mode; use --auth-dir to enable token authentication", nil))
			return
		}
		body, err := decodeBody(w, r)
		if err != nil {
			writeResponse(w, core.Failure("INVALID_INPUT", "Expected a JSON credential object", nil))
			return
		}
		token, ok := body["token"].(string)
		if !ok || len(body) != 1 {
			writeResponse(w, core.Failure("INVALID_INPUT", "Login requires only a token", nil))
			return
		}
		writeResponse(w, s.options.Auth.Login(w, r, token))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/") {
		var principal core.Principal
		var sess *session
		ok := false
		if s.options.Auth == nil {
			principal = s.localPrincipal("http")
			ok = true
		} else {
			principal, sess, ok = s.options.Auth.Authenticate(r)
			if !ok || (sess != nil && strings.HasPrefix(r.URL.Path, "/mcp")) {
				challenge := "Bearer"
				if public && a.oidc != nil && r.URL.Path == "/mcp" {
					challenge += ` resource_metadata="https://` + a.PublicHost + `/.well-known/oauth-protected-resource/mcp"`
				}
				w.Header().Set("WWW-Authenticate", challenge)
				writeResponse(w, core.Failure("UNAUTHENTICATED", "A valid credential or browser session is required", nil))
				return
			}
		}
		if sess != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.CSRF)) != 1 {
				writeResponse(w, core.Failure("FORBIDDEN", "Missing or invalid CSRF token", nil))
				return
			}
		}
		if r.URL.Path == "/api/v1/auth/tokens" || strings.HasPrefix(r.URL.Path, "/api/v1/auth/tokens/") {
			if !public || !sess.tokenAdmin() {
				writeResponse(w, core.Failure("FORBIDDEN", "An administrator browser session is required", nil))
				return
			}
			a.serveTokens(w, r, sess)
			return
		}
		if r.URL.Path == "/api/v1/auth/session" && r.Method == http.MethodGet {
			writeResponse(w, sessionResponse(Credential{ID: principal.ID, Role: principal.Role}, sess))
			return
		}
		if r.URL.Path == "/api/v1/auth/logout" && r.Method == http.MethodPost {
			if s.options.Auth != nil {
				s.options.Auth.Logout(w, r)
			}
			writeResponse(w, success(map[string]bool{"logged_out": true}))
			return
		}
		if s.draining.Load() {
			writeResponse(w, core.Failure("SERVER_DRAINING", "Server is draining; no new requests accepted", nil))
			return
		}
		if r.URL.Path == "/mcp" {
			principal.Transport = "mcp"
			w.Header().Set("X-CMDB-Role", principal.Role)
			// Reverse proxies may connect over loopback. Only the exact HTTPS host
			// already checked by validHost, sameOrigin and bearer auth is exempt.
			h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return NewMCP(s.options.Caller, principal) }, &mcp.StreamableHTTPOptions{DisableLocalhostProtection: public, Stateless: true, JSONResponse: true, MaxRequestBodyBytes: MaxBodyBytes, PropagateRequestCancellation: true})
			h.ServeHTTP(w, r)
			return
		}
		s.serveAPI(w, r, principal)
		return
	}
	if s.options.UI == nil {
		http.NotFound(w, r)
		return
	}
	s.options.UI.ServeHTTP(w, r)
}
func (s *HTTPServer) localPrincipal(transport string) core.Principal {
	p := s.options.LocalPrincipal
	if p.ID == "" {
		p.ID = "local"
	}
	if p.Role == "" {
		p.Role = "editor"
	}
	p.Transport = transport
	return p
}
func (s *HTTPServer) validHost(host string) bool {
	for _, allowed := range s.options.AllowedHosts {
		if strings.EqualFold(host, allowed) {
			return true
		}
	}
	if len(s.options.AllowedHosts) > 0 {
		return false
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	return name == "localhost" || name == "127.0.0.1" || name == "[::1]" || name == "::1"
}
func sameOrigin(r *http.Request, public bool) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" && !(r.Method == "GET" && r.URL.Path == "/") {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil || public {
		scheme = "https"
	}
	return u.Scheme == scheme && strings.EqualFold(u.Host, r.Host)
}

func decodeBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		return nil, errors.New("expected application/json")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	d.UseNumber()
	var input map[string]any
	if err := d.Decode(&input); err != nil {
		return nil, err
	}
	if input == nil {
		return nil, errors.New("object required")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("single JSON object required")
	}
	return input, nil
}

func (s *HTTPServer) serveAPI(w http.ResponseWriter, r *http.Request, p core.Principal) {
	action, input, err := routeRequest(w, r)
	if err != nil {
		writeResponse(w, core.Failure("INVALID_INPUT", err.Error(), nil))
		return
	}
	if action == "" {
		writeResponse(w, core.Failure("NOT_FOUND", "API route not found", nil))
		return
	}
	if (action == "update_entity" || action == "update_relation" || action == "delete_entity" || action == "delete_relation") && r.Header.Get("If-Match") == "" {
		writeResponse(w, core.Failure("PRECONDITION_REQUIRED", "If-Match is required; first get the record and use its object revision", nil))
		return
	}
	response := AuthorizedCall(r.Context(), s.options.Caller, action, input, p)
	if response.OK && (action == "get_entity" || action == "get_relation") {
		if data, ok := response.Data.(map[string]any); ok {
			if revision, ok := data["revision"]; ok {
				w.Header().Set("ETag", fmt.Sprintf("\"%v\"", revision))
			}
		}
	}
	writeResponse(w, response)
}

func routeRequest(w http.ResponseWriter, r *http.Request) (string, map[string]any, error) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/")
	parts := strings.Split(path, "/")
	for i, part := range parts {
		v, err := url.PathUnescape(part)
		if err != nil {
			return "", nil, errors.New("invalid path encoding")
		}
		parts[i] = v
	}
	input := map[string]any{}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		var err error
		input, err = decodeBody(w, r)
		if err != nil {
			return "", nil, errors.New("Expected one JSON object with application/json content type")
		}
	} else {
		var err error
		input, err = parseQuery(r.URL.Query())
		if err != nil {
			return "", nil, err
		}
	}
	action := ""
	switch {
	case len(parts) == 1 && parts[0] == "schema" && r.Method == "GET":
		action = "get_schema"
	case len(parts) == 1 && parts[0] == "status" && r.Method == "GET":
		action = "status"
	case len(parts) == 1 && (parts[0] == "entities" || parts[0] == "relations"):
		singular := "entity"
		plural := "entities"
		if parts[0] == "relations" {
			singular = "relation"
			plural = "relations"
		}
		switch r.Method {
		case "GET":
			action = "list_" + plural
		case "POST":
			action = "create_" + singular
			if singular == "entity" {
				if _, ok := input["entity"]; !ok {
					entity := map[string]any{}
					for k, v := range input {
						if !isMeta(k) {
							entity[k] = v
							delete(input, k)
						}
					}
					input["entity"] = entity
				}
			}
		}
	case len(parts) == 2 && (parts[0] == "entities" || parts[0] == "relations"):
		singular := "entity"
		if parts[0] == "relations" {
			singular = "relation"
		}
		if v, ok := input["id"]; ok && v != parts[1] {
			return "", nil, errors.New("body/query ID disagrees with path")
		}
		input["id"] = parts[1]
		switch r.Method {
		case "GET":
			action = "get_" + singular
		case "PATCH":
			action = "update_" + singular
		case "DELETE":
			action = "delete_" + singular
		}
	case len(parts) == 3 && parts[0] == "relations" && parts[2] == "replacement" && r.Method == "POST":
		action = "update_relation"
		if _, ok := input["replacement"]; !ok {
			replacement := map[string]any{}
			for k, v := range input {
				if !isMeta(k) {
					replacement[k] = v
					delete(input, k)
				}
			}
			input["replacement"] = replacement
		}
		input["id"] = parts[1]
	case path == "search/entities" && r.Method == "POST":
		action = "search_entities"
	case len(parts) == 2 && parts[0] == "graph" && r.Method == "POST":
		action = "get_graph"
		mode := ""
		if parts[1] == "neighbors" {
			mode = "neighbors"
		} else if parts[1] == "paths" {
			mode = "path"
		} else {
			action = ""
		}
		if action != "" {
			if existing, ok := input["mode"]; ok && existing != mode {
				return "", nil, errors.New("graph mode disagrees with route")
			}
			input["mode"] = mode
		}
	case path == "changes/preview" && r.Method == "POST":
		action = "preview_changes"
	case path == "changes/apply" && r.Method == "POST":
		action = "apply_changes"
	case path == "changes" && r.Method == "GET":
		action = "get_changes"
	case len(parts) == 2 && parts[0] == "receipts" && r.Method == "GET":
		action = "get_changes"
		input["request_id"] = parts[1]
	case len(parts) == 3 && parts[0] == "views" && parts[1] == "services" && r.Method == "GET":
		action = "inspect_service"
		input["service_id"] = parts[2]
	case path == "views/hosts/inspect" && r.Method == "POST":
		action = "inspect_host"
	case path == "views/topology" && r.Method == "POST":
		action = "get_topology"
	case path == "workflows/host-register" && r.Method == "POST":
		action = "register_host"
	case path == "workflows/service-move" && r.Method == "POST":
		action = "move_service"
	}
	if action == "" {
		return "", input, nil
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		query, err := parseQuery(r.URL.Query())
		if err != nil {
			return "", nil, err
		}
		for key, value := range query {
			if !isMeta(key) {
				return "", nil, errors.New("JSON routes accept query parameters only for matching write metadata")
			}
			if existing, ok := input[key]; ok && !equalJSON(existing, value) {
				return "", nil, errors.New("write metadata in query and JSON body must agree")
			}
			input[key] = value
		}
	}
	for key, header := range map[string]string{"expected_generation": "X-CMDB-Generation", "request_id": "Idempotency-Key", "if_db_revision": "X-CMDB-Revision", "if_revision": "If-Match"} {
		values := r.Header.Values(header)
		if len(values) > 1 {
			return "", nil, errors.New("duplicate write metadata header")
		}
		v := r.Header.Get(header)
		if v == "" {
			continue
		}
		var value any = v
		if key == "if_revision" || key == "if_db_revision" {
			if key == "if_revision" {
				if len(v) < 3 || v[0] != '"' || v[len(v)-1] != '"' {
					return "", nil, errors.New("If-Match must quote one numeric object revision")
				}
				v = v[1 : len(v)-1]
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return "", nil, errors.New("invalid revision header")
			}
			value = json.Number(strconv.FormatInt(n, 10))
		}
		if old, ok := input[key]; ok && !equalJSON(old, value) {
			return "", nil, errors.New("write metadata in header and body/query must agree")
		}
		input[key] = value
	}
	return action, input, nil
}
func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return reflect.DeepEqual(x, y)
}
func isMeta(k string) bool {
	return k == "expected_generation" || k == "request_id" || k == "if_revision" || k == "if_db_revision" || k == "schema_version"
}
func parseQuery(q url.Values) (map[string]any, error) {
	input := map[string]any{}
	for k, values := range q {
		if k == "filter" {
			filters := []any{}
			for _, v := range values {
				pair := strings.SplitN(v, "=", 2)
				if len(pair) != 2 || pair[0] == "" {
					return nil, errors.New("filter must be field=value")
				}
				// The core registry parses according to the selected field type.
				// A numeric-looking host name must remain a string.
				filters = append(filters, map[string]any{"field": pair[0], "op": "eq", "value": pair[1]})
			}
			input["filters"] = filters
			continue
		}
		if len(values) != 1 {
			return nil, errors.New("duplicate query parameter")
		}
		v := values[0]
		switch k {
		case "limit", "depth", "if_revision", "if_db_revision":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, errors.New("invalid numeric query parameter")
			}
			input[k] = json.Number(strconv.FormatInt(n, 10))
		case "include_deprecated":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, errors.New("invalid boolean query parameter")
			}
			input[k] = b
		case "fields", "types":
			input[k] = strings.Split(v, ",")
		default:
			input[k] = v
		}
	}
	return input, nil
}

func success(data any) core.Response {
	return core.Response{SchemaVersion: 1, OK: true, Data: data, Meta: map[string]any{"committed": false}}
}
func HTTPStatus(response core.Response) int {
	if response.OK {
		return 200
	}
	if response.Error == nil {
		return 500
	}
	if response.Error.Stage == "post_commit" {
		return 500
	}
	switch response.Error.Code {
	case "UNAUTHENTICATED":
		return 401
	case "FORBIDDEN", "READ_ONLY", "SOURCE_READ_ONLY":
		return 403
	case "NOT_FOUND":
		return 404
	case "ALREADY_EXISTS", "REVISION_CONFLICT", "GENERATION_MISMATCH", "IDEMPOTENCY_CONFLICT", "AMBIGUOUS_SELECTOR", "CURSOR_STALE", "VIEW_STALE", "MIGRATION_CONFLICT":
		return 409
	case "SERVER_BUSY", "SERVER_DRAINING", "DB_BUSY", "INDEX_NOT_READY":
		return 503
	case "OUTCOME_UNKNOWN":
		return 504
	case "INVALID_INPUT", "INVALID_RELATION", "SENSITIVE_INPUT", "SCHEMA_ERROR", "PRECONDITION_REQUIRED", "UNSUPPORTED", "UNSUPPORTED_OPERATION", "INCOMPATIBLE_SCHEMA":
		return 400
	default:
		return 500
	}
}
func writeResponse(w http.ResponseWriter, response core.Response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(HTTPStatus(response))
	_ = json.NewEncoder(w).Encode(response)
}
