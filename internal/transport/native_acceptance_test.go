package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"devops.local/cmdb/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This test intentionally crosses the public process/protocol boundaries using
// a real Ladybug database. Fake Caller tests cannot detect adapter/schema drift.
func TestNativePublicEntrypoints(t *testing.T) {
	if testing.Short() {
		t.Skip("native process/protocol acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, source, _, _ := runtime.Caller(0)
	module := filepath.Clean(filepath.Join(filepath.Dir(source), "../.."))
	dir := t.TempDir()
	binary := filepath.Join(dir, "cmdb")
	build := exec.CommandContext(ctx, "sh", "scripts/go.sh", "build", "-o", binary, "./cmd/cmdb")
	build.Dir = module
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build public CLI: %s: %v", output, err)
	}
	path := filepath.Join(dir, "assets.lbug")
	app, err := core.Open(core.Options{Path: path, Create: true, BufferPoolBytes: 128 << 20, LockTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	paths, err := InitCredentials(filepath.Join(dir, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(paths["credentials"])
	if err != nil {
		t.Fatal(err)
	}
	token, err := ReadToken(paths["editor"])
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewHTTP(HTTPOptions{Caller: app, Auth: auth}))
	defer server.Close()
	remoteArgs := []string{"--server", server.URL, "--token-file", paths["editor"]}
	t.Run("HTTP_MCP_CRUD_batch_tasks", func(t *testing.T) {
		client := mcp.NewClient(&mcp.Implementation{Name: "native-http-acceptance", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{token, http.DefaultTransport}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		nativeMCPScenario(t, ctx, session, "http")
	})
	t.Run("stdio_HTTP_bridge_CRUD_batch_tasks", func(t *testing.T) {
		session := nativeCommandSession(t, ctx, binary, append([]string{"mcp", "--transport", "stdio"}, remoteArgs...))
		defer session.Close()
		nativeMCPScenario(t, ctx, session, "bridge")
	})
	runCLI := func(t *testing.T, args []string, input any, wantCode string) core.Response {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = nativeCLIEnv()
		if input != nil {
			b, _ := json.Marshal(input)
			cmd.Stdin = bytes.NewReader(b)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		var response core.Response
		if json.Unmarshal(stdout.Bytes(), &response) != nil {
			t.Fatalf("CLI %v invalid stdout %q stderr %q err %v", args, stdout.String(), stderr.String(), err)
		}
		if wantCode == "" {
			if err != nil || !response.OK {
				t.Fatalf("CLI %v: %+v stderr %s err %v", args, response, stderr.String(), err)
			}
		} else if response.OK || response.Error == nil || response.Error.Code != wantCode {
			t.Fatalf("CLI %v wanted %s: %+v stderr %s err %v", args, wantCode, response, stderr.String(), err)
		}
		return response
	}
	var generation string
	t.Run("CLI_remote_CRUD_and_exclusion", func(t *testing.T) {
		schema := runCLI(t, append([]string{"schema"}, remoteArgs...), nil, "")
		generation = fmt.Sprint(schema.Meta["generation"])
		args := func(words ...string) []string { return append(append([]string{}, words...), remoteArgs...) }
		metadata := []string{"--if-generation", generation, "--request-id", "cli-remote-create"}
		create := args("entity", "create", "--id", "host:cli-sentinel", "--kind", "host", "--name", "CLI shared database")
		runCLI(t, append(create, metadata...), nil, "")
		got := runCLI(t, args("entity", "get", "host:cli-sentinel"), nil, "")
		if nativeData(t, got)["name"] != "CLI shared database" {
			t.Fatal("remote CLI read did not see its committed record")
		}
		update := args("entity", "update", "host:cli-sentinel", "--if-revision", "1", "--if-generation", generation, "--request-id", "cli-remote-update", "--file", "-")
		runCLI(t, update, map[string]any{"patch": map[string]any{"tags": []string{"remote"}}}, "")
		runCLI(t, []string{"entity", "get", "host:cli-sentinel", "--standalone", "--db", path, "--lock-timeout", "100ms"}, nil, "DB_BUSY")
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		unreachable := "http://" + listener.Addr().String()
		listener.Close()
		runCLI(t, []string{"entity", "get", "host:cli-sentinel", "--server", unreachable, "--token-file", paths["editor"]}, nil, "CONNECTION_FAILED")
		// An explicit remote target never opens even a provided valid database.
		runCLI(t, []string{"entity", "get", "host:cli-sentinel", "--server", unreachable, "--db", path}, nil, "INVALID_INPUT")
	})
	server.Close()
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("stdio_standalone_CRUD_batch_tasks", func(t *testing.T) {
		session := nativeCommandSession(t, ctx, binary, []string{"mcp", "--transport", "stdio", "--standalone", "--db", path, "--buffer-pool", "134217728"})
		defer session.Close()
		nativeMCPScenario(t, ctx, session, "standalone")
	})
	t.Run("CLI_standalone_reads_same_generation_and_deletes", func(t *testing.T) {
		args := func(words ...string) []string {
			return append(append([]string{}, words...), "--standalone", "--db", path, "--buffer-pool", "134217728")
		}
		schema := runCLI(t, args("schema"), nil, "")
		if schema.Meta["generation"] != generation {
			t.Fatal("standalone mode opened a different generation")
		}
		got := runCLI(t, args("entity", "get", "host:cli-sentinel"), nil, "")
		if nativeData(t, got)["revision"] != float64(2) {
			t.Fatalf("standalone mode did not see remote update: %+v", got)
		}
		runCLI(t, args("entity", "delete", "host:cli-sentinel", "--if-revision", "2", "--if-generation", generation, "--request-id", "cli-local-delete"), nil, "")
		retired := runCLI(t, args("entity", "get", "host:cli-sentinel"), nil, "")
		if nativeData(t, retired)["status"] != "deprecated" {
			t.Fatal("standalone delete did not persist retirement")
		}
	})
}

func nativeCLIEnv() []string {
	env := []string{}
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "CMDB_") {
			env = append(env, value)
		}
	}
	return env
}
func nativeCommandSession(t *testing.T, ctx context.Context, binary string, args []string) *mcp.ClientSession {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = nativeCLIEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "native-stdio-acceptance", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}, nil)
	if err != nil {
		t.Fatalf("stdio SDK connect %v: %v, stderr %s", args, err, stderr.String())
	}
	return session
}
func nativeData(t *testing.T, response core.Response) map[string]any {
	t.Helper()
	data, ok := response.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected object data: %+v", response)
	}
	return data
}
func nativeMCPScenario(t *testing.T, ctx context.Context, session *mcp.ClientSession, prefix string) {
	t.Helper()
	catalog, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil || len(catalog.Tools) != 21 {
		t.Fatalf("21 public tools: %+v %v", catalog, err)
	}
	call := func(action string, input map[string]any) core.Response {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cmdb_" + action, Arguments: input})
		if err != nil {
			t.Fatalf("%s transport: %v", action, err)
		}
		var response core.Response
		b, _ := json.Marshal(result.StructuredContent)
		if json.Unmarshal(b, &response) != nil || result.IsError || !response.OK {
			t.Fatalf("%s business failure: %s", action, b)
		}
		return response
	}
	schema := call("get_schema", map[string]any{})
	generation := fmt.Sprint(schema.Meta["generation"])
	sequence := 0
	write := func(action string, input map[string]any) core.Response {
		t.Helper()
		sequence++
		input["expected_generation"] = generation
		input["request_id"] = fmt.Sprintf("%s-acceptance-%d", prefix, sequence)
		return call(action, input)
	}
	host, service, endpoint := "host:"+prefix, "service:"+prefix, "endpoint:"+prefix
	for _, entity := range []map[string]any{{"id": host, "kind": "host", "name": "Public entry host"}, {"id": service, "kind": "service", "name": "Public entry service"}} {
		write("create_entity", map[string]any{"entity": entity})
	}
	read := call("get_entity", map[string]any{"id": host})
	if nativeData(t, read)["revision"] != float64(1) {
		t.Fatal("create revision is not 1")
	}
	write("update_entity", map[string]any{"id": host, "if_revision": 1, "patch": map[string]any{"owner": nil, "tags": []string{"acceptance"}, "addresses": []string{}}})
	updated := nativeData(t, call("get_entity", map[string]any{"id": host}))
	if updated["revision"] != float64(2) {
		t.Fatal("update did not increment revision")
	}
	created := write("create_relation", map[string]any{"from_id": service, "kind": "runs_on", "to_id": host})
	relation := ""
	for _, value := range nativeData(t, created)["affected"].([]any) {
		item := value.(map[string]any)
		if item["type"] == "relation" {
			relation = fmt.Sprint(item["id"])
		}
	}
	if relation == "" {
		t.Fatal("relation create did not return its stable ID")
	}
	call("get_relation", map[string]any{"id": relation})
	write("update_relation", map[string]any{"id": relation, "if_revision": 1, "patch": map[string]any{"verification": "documented"}})
	if nativeData(t, call("get_relation", map[string]any{"id": relation}))["revision"] != float64(2) {
		t.Fatal("relation update failed")
	}
	call("get_graph", map[string]any{"mode": "neighbors", "entity_id": host, "direction": "in", "depth": 1})
	call("inspect_host", map[string]any{"host_id": host})
	call("inspect_service", map[string]any{"service_id": service})
	operation := map[string]any{"op": "entity.create", "entity": map[string]any{"id": endpoint, "kind": "endpoint", "name": "Batch endpoint", "port": 18080, "protocol": "http"}}
	preview := call("preview_changes", map[string]any{"expected_generation": generation, "operations": []any{operation}})
	if preview.Meta["committed"] != false {
		t.Fatal("preview committed data")
	}
	write("apply_changes", map[string]any{"schema_version": 1, "operations": []any{operation}})
	call("get_entity", map[string]any{"id": endpoint})
	registration := map[string]any{"host": map[string]any{"id": "host:" + prefix + "-managed", "name": "Registered SSH host", "addresses": []string{"192.0.2.20"}, "scope": "acceptance"}, "management_access": []any{map[string]any{"key": "ssh", "protocol": "ssh", "transport": "tcp", "address": "192.0.2.20", "scope": "acceptance", "port": 22}}, "dry_run": true, "expected_generation": generation}
	call("register_host", registration)
	registration["dry_run"] = false
	write("register_host", registration)
	inspection := call("inspect_host", map[string]any{"host_id": "host:" + prefix + "-managed"})
	if len(nativeData(t, inspection)["management_access"].([]any)) != 1 {
		t.Fatal("registered management listener was not inspectable")
	}
	call("get_topology", map[string]any{"view": "overview"})
	write("delete_relation", map[string]any{"id": relation, "if_revision": 2})
	if nativeData(t, call("get_relation", map[string]any{"id": relation}))["status"] != "deprecated" {
		t.Fatal("relation deletion is not retirement")
	}
	for _, item := range []struct {
		id       string
		revision int
	}{{host, 2}, {service, 1}, {endpoint, 1}} {
		write("delete_entity", map[string]any{"id": item.id, "if_revision": item.revision})
		if nativeData(t, call("get_entity", map[string]any{"id": item.id}))["status"] != "deprecated" {
			t.Fatal("entity deletion is not retirement")
		}
	}
}
