package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"devops.local/cmdb/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeCaller struct {
	mu        sync.Mutex
	calls     int
	action    string
	input     map[string]any
	principal core.Principal
	block     chan struct{}
	entered   chan struct{}
}

func (f *fakeCaller) Call(ctx context.Context, action string, input map[string]any, p core.Principal) core.Response {
	f.mu.Lock()
	f.calls++
	f.action = action
	f.input = input
	f.principal = p
	f.mu.Unlock()
	if f.block != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
		<-f.block
	}
	return core.Response{SchemaVersion: 1, OK: true, Data: map[string]any{"id": "host:test", "revision": 7, "action": action}, Meta: map[string]any{"generation": "g1", "db_revision": 9, "committed": IsWrite(action, input)}}
}
func testHTTP(t *testing.T, f *fakeCaller) (*HTTPServer, *httptest.Server, map[string]string) {
	t.Helper()
	paths, err := InitCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(paths["credentials"])
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHTTP(HTTPOptions{Caller: f, Auth: auth})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	tokens := map[string]string{}
	for _, role := range []string{"editor", "reader"} {
		tokens[role], err = ReadToken(paths[role])
		if err != nil {
			t.Fatal(err)
		}
	}
	return handler, server, tokens
}
func request(t *testing.T, client *http.Client, method, url, token string, input any, headers map[string]string) (*http.Response, core.Response) {
	t.Helper()
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result core.Response
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return response, result
}
func TestHTTPAuthenticationMetadataAndRole(t *testing.T) {
	f := &fakeCaller{}
	_, server, tokens := testHTTP(t, f)
	_, result := request(t, server.Client(), "GET", server.URL+"/api/v1/schema", "", nil, nil)
	if result.Error == nil || result.Error.Code != "UNAUTHENTICATED" {
		t.Fatalf("unauthenticated: %+v", result)
	}
	create := map[string]any{"entity": map[string]any{"id": "host:test", "kind": "host", "name": "test"}, "expected_generation": "g1", "request_id": "r1"}
	_, result = request(t, server.Client(), "POST", server.URL+"/api/v1/entities", tokens["reader"], create, nil)
	if result.Error == nil || result.Error.Code != "FORBIDDEN" || f.calls != 0 {
		t.Fatalf("reader write: %+v", result)
	}
	_, result = request(t, server.Client(), "POST", server.URL+"/api/v1/entities", tokens["editor"], create, map[string]string{"X-CMDB-Generation": "g2"})
	if result.Error == nil || result.Error.Code != "INVALID_INPUT" || f.calls != 0 {
		t.Fatalf("conflicting generation: %+v", result)
	}
	_, result = request(t, server.Client(), "POST", server.URL+"/api/v1/entities", tokens["editor"], create, nil)
	if !result.OK || f.action != "create_entity" || f.principal.ID != "local-editor" || f.principal.Transport != "http" {
		t.Fatalf("editor create: %+v", result)
	}
	response, result := request(t, server.Client(), "GET", server.URL+"/api/v1/entities/host:test", tokens["reader"], nil, nil)
	if !result.OK || response.Header.Get("ETag") != "\"7\"" {
		t.Fatalf("etag: %v %+v", response.Header, result)
	}
	_, result = request(t, server.Client(), "POST", server.URL+"/api/v1/workflows/host-register", tokens["reader"], map[string]any{"host": map[string]any{}, "dry_run": true, "expected_generation": "g1"}, nil)
	if !result.OK {
		t.Fatalf("reader preview: %+v", result)
	}
}

func TestLocalNoAuthUsesConfiguredPrincipal(t *testing.T) {
	f := &fakeCaller{}
	handler := NewHTTP(HTTPOptions{
		Caller:         f,
		LocalPrincipal: core.Principal{ID: "local-uid:501", Role: "editor", ClientKind: "local"},
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	_, result := request(t, server.Client(), "GET", server.URL+"/api/v1/auth/session", "", nil, nil)
	if !result.OK {
		t.Fatalf("local session: %+v", result)
	}
	session := result.Data.(map[string]any)
	principal := session["principal"].(map[string]any)
	if principal["id"] != "local-uid:501" || principal["role"] != "editor" || session["csrf_token"] != "" {
		t.Fatalf("local session principal: %+v", session)
	}

	_, result = request(t, server.Client(), "POST", server.URL+"/api/v1/entities", "", map[string]any{
		"entity": map[string]any{"id": "host:local", "kind": "host", "name": "local"},
	}, nil)
	if !result.OK || f.principal.ID != "local-uid:501" || f.principal.Role != "editor" || f.principal.Transport != "http" {
		t.Fatalf("local write: %+v principal=%+v", result, f.principal)
	}
}

func TestBrowserSessionCSRFOriginAndLogout(t *testing.T) {
	f := &fakeCaller{}
	_, server, tokens := testHTTP(t, f)
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	response, result := request(t, client, "POST", server.URL+"/api/v1/auth/login", "", map[string]string{"token": tokens["editor"]}, map[string]string{"Origin": server.URL})
	if !result.OK || len(response.Cookies()) != 1 || !response.Cookies()[0].HttpOnly || response.Cookies()[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("login failed: %+v", result)
	}
	data := result.Data.(map[string]any)
	csrf := data["csrf_token"].(string)
	_, result = request(t, client, "POST", server.URL+"/api/v1/views/topology", "", map[string]string{"view": "overview"}, nil)
	if result.Error == nil || result.Error.Code != "FORBIDDEN" || f.calls != 0 {
		t.Fatalf("missing csrf: %+v", result)
	}
	_, result = request(t, client, "POST", server.URL+"/api/v1/views/topology", "", map[string]string{"view": "overview"}, map[string]string{"X-CSRF-Token": csrf, "Origin": server.URL})
	if !result.OK {
		t.Fatal(result)
	}
	_, result = request(t, client, "GET", server.URL+"/api/v1/schema", tokens["editor"], nil, map[string]string{"Origin": "https://malicious.invalid"})
	if result.Error == nil || result.Error.Code != "FORBIDDEN" {
		t.Fatalf("cross origin: %+v", result)
	}
	_, result = request(t, client, "POST", server.URL+"/api/v1/auth/logout", "", map[string]any{}, map[string]string{"X-CSRF-Token": csrf})
	if !result.OK {
		t.Fatal(result)
	}
	_, result = request(t, client, "GET", server.URL+"/api/v1/auth/session", "", nil, nil)
	if result.Error == nil || result.Error.Code != "UNAUTHENTICATED" {
		t.Fatalf("logout did not revoke: %+v", result)
	}
}

func TestHealthIndependentAndDraining(t *testing.T) {
	f := &fakeCaller{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	handler, server, tokens := testHTTP(t, f)
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequest("GET", server.URL+"/api/v1/schema", nil)
		req.Header.Set("Authorization", "Bearer "+tokens["editor"])
		res, err := server.Client().Do(req)
		if err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request not admitted")
	}
	_, result := request(t, server.Client(), "GET", server.URL+"/healthz", "", nil, nil)
	if !result.OK {
		t.Fatal(result)
	}
	handler.Drain()
	response, result := request(t, server.Client(), "GET", server.URL+"/readyz", "", nil, nil)
	if response.StatusCode != 503 || result.Error.Code != "SERVER_DRAINING" {
		t.Fatal(result)
	}
	_, result = request(t, server.Client(), "GET", server.URL+"/api/v1/schema", tokens["editor"], nil, nil)
	if result.Error == nil || result.Error.Code != "SERVER_DRAINING" {
		t.Fatal(result)
	}
	close(f.block)
	<-done
}

func TestCredentialFilesPrivateAndHashesOnly(t *testing.T) {
	dir := t.TempDir()
	paths, err := InitCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		stat, err := os.Stat(path)
		if err != nil || stat.Mode().Perm() != 0600 {
			t.Fatalf("private mode: %s %v", path, err)
		}
	}
	b, _ := os.ReadFile(paths["credentials"])
	token, _ := ReadToken(paths["editor"])
	if strings.Contains(string(b), token) {
		t.Fatal("server file contains client token")
	}
	if _, err := InitCredentials(dir); err == nil {
		t.Fatal("init overwrote credentials")
	}
	if err := os.Chmod(paths["reader"], 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadToken(paths["reader"]); err == nil {
		t.Fatal("accepted public token file")
	}
	if _, err := NewAuth(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("accepted absent credentials")
	}
}

func TestCredentialRotationRevokesTokenAndSessions(t *testing.T) {
	dir := t.TempDir()
	paths, err := InitCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(paths["credentials"])
	if err != nil {
		t.Fatal(err)
	}
	old, _ := ReadToken(paths["editor"])
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://localhost/api/v1/auth/login", nil)
	if response := auth.Login(recorder, req, old); !response.OK {
		t.Fatal(response)
	}
	cookie := recorder.Result().Cookies()[0]
	if _, err := RotateCredential(dir, "editor"); err != nil {
		t.Fatal(err)
	}
	if _, ok := auth.credential(old); ok {
		t.Fatal("old token remained valid")
	}
	newToken, _ := ReadToken(paths["editor"])
	credential, ok := auth.credential(newToken)
	if !ok || credential.ID != "local-editor" {
		t.Fatal("new credential lost stable identity")
	}
	req = httptest.NewRequest("GET", "http://localhost/api/v1/schema", nil)
	req.AddCookie(cookie)
	if _, _, ok := auth.Authenticate(req); ok {
		t.Fatal("rotation did not revoke old session")
	}
}

func TestMCPAllToolsStructuredFailureAndSelectorSchema(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f := &fakeCaller{}
	server := NewMCP(f, core.Principal{ID: "reader", Role: "reader", Transport: "stdio"})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "cmdb-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 21 {
		t.Fatalf("tools count: %d", len(listed.Tools))
	}
	if result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_get_schema"}); err != nil || result.IsError {
		t.Fatalf("no-arguments schema: %+v %v", result, err)
	}
	f.mu.Lock()
	f.calls = 0
	f.mu.Unlock()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_inspect_host", Arguments: map[string]any{"host_id": "host:a", "address": "192.0.2.10"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || f.calls != 0 {
		t.Fatalf("ambiguous selector admitted: %+v", res)
	}
	var failure core.Response
	b, _ := json.Marshal(res.StructuredContent)
	if json.Unmarshal(b, &failure) != nil || failure.Error == nil || failure.Error.Code != "INVALID_INPUT" {
		t.Fatalf("failure not envelope: %s", b)
	}
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_get_topology", Arguments: map[string]any{"view": "deployment", "root_id": "host:test", "depth": 1}})
	if err != nil || res.IsError || f.action != "get_topology" || f.input["depth"] != json.Number("1") {
		t.Fatalf("topology: %+v %v", res, err)
	}
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_delete_entity", Arguments: map[string]any{"id": "host:test", "if_revision": 7, "expected_generation": "g1", "request_id": "r1"}})
	if err != nil || !res.IsError {
		t.Fatalf("reader delete: %+v %v", res, err)
	}
	b, _ = json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(b, &failure)
	if failure.Error == nil || failure.Error.Code != "FORBIDDEN" {
		t.Fatalf("reader failure: %s", b)
	}
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}
func TestStreamableHTTPMCPUsesAuthenticatedPrincipal(t *testing.T) {
	f := &fakeCaller{}
	_, server, tokens := testHTTP(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{tokens["reader"], http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_get_entity", Arguments: map[string]any{"id": "host:test"}})
	if err != nil || res.IsError || f.principal.ID != "local-reader" || f.principal.Transport != "mcp" {
		t.Fatalf("HTTP MCP: %+v %v principal %+v", res, err, f.principal)
	}
}

func TestEveryPublicToolHasAnExecutableTypedInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := &fakeCaller{}
	server := NewMCP(f, core.Principal{ID: "editor", Role: "editor", Transport: "stdio"})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "catalog-acceptance", Version: "1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	entity := map[string]any{"id": "host:test", "kind": "host", "name": "Example"}
	common := map[string]any{"expected_generation": "g1", "request_id": "request-1"}
	with := func(m map[string]any) map[string]any {
		for k, v := range common {
			m[k] = v
		}
		return m
	}
	operation := map[string]any{"op": "entity.create", "entity": entity}
	cases := map[string]map[string]any{
		"get_schema": {"section": "recipes"}, "list_entities": {"kind": "host", "filters": []any{map[string]any{"field": "status", "op": "eq", "value": "active"}}}, "search_entities": {"query": "192.0.2.10"}, "get_entity": {"id": "host:test"},
		"create_entity": with(map[string]any{"entity": entity}), "update_entity": with(map[string]any{"id": "host:test", "patch": map[string]any{"owner": nil}, "if_revision": 1}), "delete_entity": with(map[string]any{"id": "host:test", "if_revision": 1}),
		"list_relations": {"from_id": "service:test", "kind": "runs_on"}, "get_relation": {"id": "link-test"}, "create_relation": with(map[string]any{"from_id": "service:test", "to_id": "host:test", "kind": "runs_on"}), "update_relation": with(map[string]any{"id": "link-test", "if_revision": 1, "replacement": map[string]any{"to_id": "host:next"}}), "delete_relation": with(map[string]any{"id": "link-test", "if_revision": 1}),
		"get_graph": {"mode": "path", "from_id": "host:test", "to_id": "service:test", "direction": "both", "depth": 2}, "preview_changes": {"expected_generation": "g1", "operations": []any{operation}}, "apply_changes": with(map[string]any{"operations": []any{operation}}), "get_changes": {"request_id": "request-1", "generation": "g1"},
		"inspect_service": {"service_id": "service:test"}, "move_service": with(map[string]any{"service_id": "service:test", "source_relation_id": "link-test", "target_host_id": "host:next", "if_revision": 1}), "inspect_host": {"address": "192.0.2.10", "scope": "example"}, "register_host": with(map[string]any{"host": entity, "management_access": []any{map[string]any{"key": "ssh", "protocol": "ssh", "transport": "tcp", "address": "192.0.2.10", "scope": "example", "port": 22}}}), "get_topology": {"view": "overview"},
	}
	for _, tool := range Tools() {
		input, ok := cases[tool.Action]
		if !ok {
			t.Errorf("missing public example for %s", tool.Action)
			continue
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_" + tool.Action, Arguments: input})
		if err != nil || res.IsError {
			t.Errorf("%s rejected its typed input: %+v %v", tool.Action, res, err)
			continue
		}
		var envelope core.Response
		b, _ := json.Marshal(res.StructuredContent)
		if json.Unmarshal(b, &envelope) != nil || !envelope.OK {
			t.Errorf("%s lacks unified structured envelope: %s", tool.Action, b)
		}
		f.mu.Lock()
		action := f.action
		f.mu.Unlock()
		if action != tool.Action {
			t.Errorf("%s dispatched %s", tool.Action, action)
		}
	}
}

func TestRemotePreservesIntentAndNoFallback(t *testing.T) {
	f := &fakeCaller{}
	_, server, tokens := testHTTP(t, f)
	client, err := NewRemote(server.URL, tokens["editor"])
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"id": "host:test", "patch": map[string]any{"name": nil, "addresses": []any{}}, "if_revision": json.Number("7"), "expected_generation": "old-generation", "request_id": "original-key"}
	response := client.Call(context.Background(), "update_entity", input, core.Principal{})
	if !response.OK || f.input["expected_generation"] != "old-generation" || f.input["request_id"] != "original-key" {
		t.Fatalf("intent modified: %+v", f.input)
	}
	if patch := f.input["patch"].(map[string]any); patch["name"] != nil || len(patch["addresses"].([]any)) != 0 {
		t.Fatal("patch states lost")
	}
	if input["expected_generation"] != "old-generation" {
		t.Fatal("caller input changed")
	}
	server.Close()
	response = client.Call(context.Background(), "get_entity", map[string]any{"id": "host:test"}, core.Principal{})
	if response.OK || response.Error.Code != "CONNECTION_FAILED" {
		t.Fatalf("connection failure not explicit: %+v", response)
	}
}

func TestUnknownWriteOutcome(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/schema" {
			writeResponse(w, success(map[string]any{"schema_version": 1}))
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		hijacker := w.(http.Hijacker)
		conn, _, _ := hijacker.Hijack()
		conn.Close()
	}))
	defer server.Close()
	client, _ := NewRemote(server.URL, "test-token")
	response := client.Call(context.Background(), "apply_changes", map[string]any{"request_id": "keep-key", "expected_generation": "keep-generation", "operations": []any{}}, core.Principal{})
	if response.OK || response.Error.Code != "OUTCOME_UNKNOWN" || response.Meta["committed"] != nil || response.Meta["request_id"] != "keep-key" {
		t.Fatalf("unknown write: %+v", response)
	}
}
