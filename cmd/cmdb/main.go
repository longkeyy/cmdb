package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"devops.local/cmdb/internal/core"
	"devops.local/cmdb/internal/transport"
	"devops.local/cmdb/web"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

type options struct {
	flags map[string][]string
	words []string
}

func (o options) get(key string) string {
	values := o.flags[key]
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
func (o options) has(key string) bool   { _, ok := o.flags[key]; return ok }
func (o options) truth(key string) bool { return o.has(key) && o.get(key) != "false" }
func (o options) duration(key string, def time.Duration) (time.Duration, error) {
	if !o.has(key) {
		return def, nil
	}
	return time.ParseDuration(o.get(key))
}

var boolFlags = map[string]bool{"standalone": true, "read-only": true, "dry-run": true, "overwrite": true, "include-deprecated": true, "help": true}
var knownFlags = map[string]bool{}

func init() {
	for _, key := range strings.Fields("db server format token-file auth-dir host port lock-timeout buffer-pool if-generation request-id if-revision if-db-revision file out from to type types id kind name address scope limit cursor fields section depth direction root view project environment service source-relation target-host target-if-revision transport instance-id target sources markdown inventory plan role input") {
		knownFlags[key] = true
	}
	for key := range boolFlags {
		knownFlags[key] = true
	}
	knownFlags["where"] = true
}

// Options can appear before or after commands. Repeated global options must agree.
func parse(args []string) (options, error) {
	o := options{flags: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			o.words = append(o.words, args[i+1:]...)
			break
		}
		if arg == "-h" {
			arg = "--help"
		}
		if !strings.HasPrefix(arg, "--") {
			o.words = append(o.words, arg)
			continue
		}
		pair := strings.SplitN(strings.TrimPrefix(arg, "--"), "=", 2)
		key := pair[0]
		if !knownFlags[key] {
			return o, fmt.Errorf("unknown option --%s", key)
		}
		value := "true"
		if len(pair) == 2 {
			value = pair[1]
		} else if !boolFlags[key] {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return o, fmt.Errorf("missing value for --%s", key)
			}
			value = args[i]
		}
		if boolFlags[key] && value != "true" && value != "false" {
			return o, fmt.Errorf("--%s accepts true or false", key)
		}
		if prior := o.flags[key]; len(prior) > 0 && key != "where" && key != "address" && key != "type" && prior[0] != value {
			return o, fmt.Errorf("conflicting values for --%s", key)
		}
		o.flags[key] = append(o.flags[key], value)
	}
	return o, nil
}

func run(args []string, in io.Reader, out, diagnostics io.Writer) int {
	o, err := parse(args)
	if err != nil {
		for _, arg := range args {
			if arg == "mcp" {
				out = diagnostics
				break
			}
		}
		return emit(out, core.Failure("INVALID_INPUT", err.Error(), nil), "json", "")
	}
	if len(o.words) == 0 || o.truth("help") {
		fmt.Fprint(out, helpText)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	command := o.words[0]
	if command == "mcp" {
		// The SDK owns stdout exclusively, including startup failure paths.
		out = diagnostics
	}
	// Administrative commands can write files before core authorizes an action.
	if o.truth("read-only") {
		migrationApply := command == "migrate" && len(o.words) > 1 && o.words[1] == "apply"
		if command == "init" || command == "auth" || command == "restore" || command == "reindex" || migrationApply {
			return emit(out, core.Failure("FORBIDDEN", "This command cannot run in read-only mode", nil), "json", "")
		}
	}
	if command == "auth" {
		if len(o.words) != 2 || (o.words[1] != "init" && o.words[1] != "rotate") {
			return emit(out, core.Failure("INVALID_INPUT", "Use cmdb auth init or auth rotate --role reader|editor [--auth-dir private-directory]", nil), "json", "")
		}
		dir := o.get("auth-dir")
		if dir == "" {
			dir = transport.DefaultAuthDir()
		}
		var paths map[string]string
		if o.words[1] == "rotate" {
			paths, err = transport.RotateCredential(dir, o.get("role"))
		} else {
			paths, err = transport.InitCredentials(dir)
		}
		if err != nil {
			return emit(out, core.Failure("CONFIG_ERROR", "Credential initialization failed; existing files are never overwritten", nil), "json", "")
		}
		return emit(out, ok(paths), "json", "")
	}
	if command == "migrate" || command == "export" || command == "restore" || command == "reindex" {
		if !o.truth("standalone") || o.has("server") {
			return emit(out, core.Failure("INVALID_INPUT", "Maintenance requires explicit --standalone; --server is not allowed", nil), "json", "")
		}
		if !o.has("db") {
			if configured := os.Getenv("CMDB_DATABASE"); configured != "" {
				o.flags["db"] = []string{configured}
			} else if command == "export" || command == "reindex" {
				path, pathErr := defaultDatabasePath()
				if pathErr != nil {
					return emit(out, core.Failure("CONFIG_ERROR", "Cannot resolve the default database path", nil), "json", "")
				}
				o.flags["db"] = []string{path}
			}
		}
		return emit(out, transport.RunMaintenance(ctx, command, o.words[1:], o.flags), "json", "")
	}
	if command == "init" || command == "serve" {
		if o.has("server") {
			return emit(out, core.Failure("INVALID_INPUT", "init/serve own a local database and do not accept --server", nil), "json", "")
		}
		app, err := openLocal(o, command == "init")
		if err != nil {
			return emit(out, openFailure(err), "json", "")
		}
		if command == "init" {
			response := app.Call(ctx, "status", map[string]any{}, localPrincipal(o, "local"))
			closeErr := app.Close()
			if closeErr != nil {
				return emit(out, openFailure(closeErr), "json", "")
			}
			return emit(out, response, "json", "")
		}
		defer app.Close()
		return serve(ctx, app, o, diagnostics)
	}
	caller, closeCaller, principal, err := connect(o, command == "mcp")
	if err != nil {
		var usage *commandUsageError
		if errors.As(err, &usage) {
			return emit(out, core.Failure("INVALID_INPUT", err.Error(), nil), "json", "")
		}
		if strings.Contains(err.Error(), "DB_BUSY") {
			return emit(out, openFailure(err), "json", "")
		}
		return emit(out, core.Failure("CONFIG_ERROR", err.Error(), nil), "json", "")
	}
	defer closeCaller()
	if command == "mcp" {
		if o.has("transport") && o.get("transport") != "stdio" {
			fmt.Fprintln(diagnostics, "cmdb mcp only supports stdio; use cmdb serve for HTTP MCP")
			return 2
		}
		if err := transport.NewMCP(caller, principal).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			fmt.Fprintln(diagnostics, "stdio MCP stopped:", err)
			return 7
		}
		return 0
	}
	action, input, err := buildCommand(o, in)
	if err != nil {
		return emit(out, core.Failure("INVALID_INPUT", err.Error(), nil), "json", "")
	}
	if action == "doctor" && !o.truth("standalone") {
		return emit(out, core.Failure("INVALID_INPUT", "doctor requires explicit --standalone and an offline database", nil), "json", "")
	}
	if transport.IsWrite(action, input) {
		if _, ok := input["request_id"]; !ok {
			input["request_id"] = transport.RandomID()
			fmt.Fprintln(diagnostics, "request_id:", input["request_id"])
		}
	}
	response := transport.AuthorizedCall(ctx, caller, action, input, principal)
	format := o.get("format")
	if format == "" {
		format = "json"
	}
	return emitOptions(out, response, format, o.get("out"), o.truth("overwrite"))
}

type commandUsageError struct{ message string }

func (e *commandUsageError) Error() string { return e.message }

func connect(o options, stdio bool) (core.Caller, func(), core.Principal, error) {
	server := o.get("server")
	if server == "" {
		server = os.Getenv("CMDB_SERVER")
	}
	if o.truth("standalone") {
		if o.has("server") {
			return nil, nil, core.Principal{}, &commandUsageError{"--standalone and explicit --server are mutually exclusive"}
		}
		app, err := openLocal(o, false)
		if err != nil {
			return nil, nil, core.Principal{}, err
		}
		kind := "local"
		if stdio {
			kind = "stdio"
		}
		return app, func() { _ = app.Close() }, localPrincipal(o, kind), nil
	}
	if o.has("db") {
		return nil, nil, core.Principal{}, &commandUsageError{"client mode does not accept --db; explicitly select --standalone"}
	}
	if server == "" {
		return nil, nil, core.Principal{}, &commandUsageError{"set --server or CMDB_SERVER, or explicitly use --standalone --db"}
	}
	token := os.Getenv("CMDB_TOKEN")
	path := o.get("token-file")
	if path == "" {
		path = os.Getenv("CMDB_TOKEN_FILE")
	}
	if path != "" {
		var err error
		token, err = transport.ReadToken(path)
		if err != nil {
			return nil, nil, core.Principal{}, errors.New("cannot read private token file (requires mode0600)")
		}
	}
	c, err := transport.NewRemote(server, token)
	if err != nil {
		return nil, nil, core.Principal{}, err
	}
	c.InstanceID = o.get("instance-id")
	role := "editor" // The remote credential, not this local hint, authorizes writes.
	if o.truth("read-only") {
		role = "reader"
	}
	return c, func() {}, core.Principal{Role: role, Transport: "http", ClientKind: "cli"}, nil
}
func localPrincipal(o options, kind string) core.Principal {
	role := "editor"
	if o.truth("read-only") {
		role = "reader"
	}
	clientKind := "cli"
	if kind == "stdio" {
		clientKind = "mcp-stdio"
	}
	return core.Principal{ID: fmt.Sprintf("local-uid:%d", os.Getuid()), Role: role, Transport: kind, ClientKind: clientKind}
}
func openLocal(o options, create bool) (*core.App, error) {
	path := o.get("db")
	var err error
	if path == "" {
		path = os.Getenv("CMDB_DATABASE")
	}
	if path == "" {
		path, err = defaultDatabasePath()
		if err != nil {
			return nil, errors.New("provide --db or CMDB_DATABASE; home directory is unavailable")
		}
	}
	duration, err := o.duration("lock-timeout", 5*time.Second)
	if err != nil || duration < 0 {
		return nil, errors.New("invalid --lock-timeout duration")
	}
	buffer := uint64(256 << 20)
	if o.has("buffer-pool") {
		buffer, err = strconv.ParseUint(o.get("buffer-pool"), 10, 64)
		if err != nil || buffer == 0 {
			return nil, errors.New("--buffer-pool must be positive bytes")
		}
	}
	return core.Open(core.Options{Path: path, Create: create, ReadOnly: o.truth("read-only"), BufferPoolBytes: buffer, LockTimeout: duration})
}
func defaultDatabasePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cmdb", "main.lbdb"), nil
}
func openFailure(err error) core.Response {
	code := "STORAGE_ERROR"
	if strings.Contains(err.Error(), "DB_BUSY") {
		code = "DB_BUSY"
	} else if strings.Contains(err.Error(), "not exist") {
		code = "NOT_FOUND"
	}
	return core.Failure(code, err.Error(), nil)
}

func serve(ctx context.Context, app *core.App, o options, diagnostics io.Writer) int {
	host := o.get("host")
	if host == "" {
		host = "127.0.0.1"
	}
	localOnly := host == "localhost"
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		localOnly = true
	}
	useAuth := o.has("auth-dir") || !localOnly || os.Getenv("CMDB_PUBLIC_URL") != "" || os.Getenv("CMDB_OIDC_ISSUER") != ""
	var auth *transport.Auth
	if useAuth {
		dir := o.get("auth-dir")
		if dir == "" {
			dir = transport.DefaultAuthDir()
		}
		var err error
		auth, err = transport.NewAuth(filepath.Join(dir, "credentials.json"))
		if err != nil {
			fmt.Fprintln(diagnostics, "Private credentials are required; run cmdb auth init first, or bind to localhost for local no-auth mode.")
			return 8
		}
		if err := auth.ConfigureWeb(diagnostics); err != nil {
			fmt.Fprintln(diagnostics, err)
			return 8
		}
	}
	port := o.get("port")
	if port == "" {
		port = "0"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		fmt.Fprintln(diagnostics, "Invalid --port")
		return 2
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		fmt.Fprintln(diagnostics, "Cannot listen:", err)
		return 7
	}
	address := listener.Addr().String()
	_, actualPort, _ := net.SplitHostPort(address)
	allowed := []string{net.JoinHostPort("127.0.0.1", actualPort), address, net.JoinHostPort(host, actualPort)}
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		allowed = append(allowed, net.JoinHostPort("localhost", actualPort), net.JoinHostPort("127.0.0.1", actualPort), net.JoinHostPort("::1", actualPort))
	}
	principal := core.Principal{ID: fmt.Sprintf("local-uid:%d", os.Getuid()), Role: "editor", ClientKind: "local"}
	if auth != nil && auth.PublicHost != "" {
		allowed = append(allowed, auth.PublicHost)
	}
	handler := transport.NewHTTP(transport.HTTPOptions{Caller: app, Auth: auth, LocalPrincipal: principal, UI: web.Handler(), AllowedHosts: allowed})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	mode := "token-auth"
	if !useAuth {
		mode = "local-no-auth"
	}
	fmt.Fprintln(diagnostics, "CMDB ready at http://"+address+" ("+mode+"; UI /, API /api/v1, MCP /mcp)")
	select {
	case err := <-done:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(diagnostics, "HTTP server failed:", err)
			return 7
		}
		return 0
	case <-ctx.Done():
		handler.Drain()
		// An uncancelled shutdown waits for accepted native calls to finish. The
		// database lock remains held until App.Close after Shutdown returns.
		if err := server.Shutdown(context.Background()); err != nil {
			fmt.Fprintln(diagnostics, "Shutdown failed:", err)
			return 6
		}
		return 0
	}
}

func ok(data any) core.Response {
	return core.Response{SchemaVersion: 1, OK: true, Data: data, Meta: map[string]any{"committed": false}}
}
func emit(out io.Writer, response core.Response, format, path string) int {
	return emitOptions(out, response, format, path, false)
}
func emitOptions(out io.Writer, response core.Response, format, path string, overwrite bool) int {
	var content []byte
	var err error
	if format == "mermaid" && response.OK {
		content, err = mermaid(response)
	} else if format == "json" || !response.OK {
		content, err = json.MarshalIndent(response, "", "  ")
		content = append(content, '\n')
	} else {
		response = core.Failure("INVALID_INPUT", "Supported ordinary output formats are json and mermaid; export formats use the offline export command", nil)
		content, _ = json.Marshal(response)
		content = append(content, '\n')
	}
	if err != nil {
		response = core.Failure("INVALID_INPUT", err.Error(), nil)
		content, _ = json.Marshal(response)
		content = append(content, '\n')
	}
	if path != "" && response.OK {
		if err := writeOutput(path, content, overwrite); err != nil {
			response = core.Failure("STORAGE_ERROR", "Cannot write output; existing files require --overwrite", nil)
			content, _ = json.Marshal(response)
			content = append(content, '\n')
			_, _ = out.Write(content)
		}
	} else {
		_, _ = out.Write(content)
	}
	if response.OK {
		return 0
	}
	if response.Error == nil {
		return 6
	}
	switch response.Error.Code {
	case "INVALID_INPUT", "INVALID_RELATION", "SENSITIVE_INPUT", "CONFIG_ERROR", "SCHEMA_ERROR", "PRECONDITION_REQUIRED", "UNSUPPORTED", "UNSUPPORTED_OPERATION", "INCOMPATIBLE_SCHEMA":
		return 2
	case "NOT_FOUND":
		return 3
	case "ALREADY_EXISTS", "REVISION_CONFLICT", "GENERATION_MISMATCH", "IDEMPOTENCY_CONFLICT", "MIGRATION_CONFLICT", "AMBIGUOUS_SELECTOR", "INSTANCE_MISMATCH", "CURSOR_STALE", "VIEW_STALE":
		return 4
	case "DB_BUSY", "SERVER_BUSY", "SERVER_DRAINING":
		return 5
	case "CONNECTION_FAILED", "OUTCOME_UNKNOWN", "PROTOCOL_ERROR":
		return 7
	case "UNAUTHENTICATED", "FORBIDDEN", "READ_ONLY", "SOURCE_READ_ONLY":
		return 8
	default:
		return 6
	}
}
func writeOutput(path string, b []byte, overwrite bool) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".cmdb-output-*")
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
	if overwrite {
		return os.Rename(tmp, path)
	}
	return os.Link(tmp, path)
}

const helpText = `cmdb: local CMDB with a shared CLI, UI and MCP application

Start:
  cmdb init                         # defaults to ~/.cmdb/main.lbdb
  cmdb auth init --auth-dir "$HOME/.config/cmdb"
  cmdb auth rotate --auth-dir "$HOME/.config/cmdb" --role editor
  cmdb serve                       # localhost: no auth; opens ~/.cmdb/main.lbdb
  cmdb serve --auth-dir "$HOME/.config/cmdb" --host 127.0.0.1
  cmdb --server http://127.0.0.1:PORT --token-file "$HOME/.config/cmdb/editor.token" schema

Commands:
  schema [--section recipes|entities|relations|operations|capabilities]
  help recipes
  status
  entity create|upsert --file entity.json
  entity get ID | list [--kind KIND] [--where field=value]
  entity update|patch ID --file patch.json --if-revision N
  entity delete|retire ID --if-revision N
  relation create|upsert --file relation.json
  relation get ID | list [--from ID] [--to ID] [--type KIND]
  relation update ID --file patch-or-replacement.json --if-revision N
  relation delete|retire ID --if-revision N
  search KEYWORDS [--kind KIND]
  graph neighbors ID [--direction out|in|both] [--depth 1..5]
  graph path FROM TO [--types kind,kind] [--depth 1..5]
  topology --view overview|deployment|traffic [--root ID] [--depth N]
  host inspect [--address IP --scope SCOPE | --id HOST_ID]
  host register --file host-register.json [--dry-run]
  service inspect ID
  service move --file move.json [--dry-run]
  apply --file changes.json [--dry-run] [--if-revision DB_REVISION]
  changes [--id ENTITY_ID | --request-id RECEIPT_ID]
  --standalone --db PATH doctor|export|restore|reindex
  --standalone migrate plan|apply [migration options]
  mcp [--server URL | --standalone --db PATH] [--read-only]

Global flags work anywhere: --server, --db, --standalone, --format json,
--token-file, --read-only, --lock-timeout 5s, --if-generation GENERATION,
--request-id KEY, --out PATH [--overwrite]. --file - reads stdin JSON.
Actual writes require the generation you observed and existing object revisions.
No connection failure falls back to a local database. MCP stdout is protocol only.
`
