package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	lbug "github.com/LadybugDB/go-ladybug"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

type job struct {
	ctx       context.Context
	action    string
	input     record
	principal Principal
	reply     chan Response
	started   atomic.Bool
}
type App struct {
	options   Options
	path      string
	lock      *os.File
	db        *lbug.Database
	conn      *lbug.Connection
	state     state
	jobs      chan *job
	closeOnce sync.Once
	done      chan struct{}
	mu        sync.RWMutex
	closing   bool
}

func Open(options Options) (*App, error) {
	if options.Path == "" {
		return nil, errors.New("database path is required")
	}
	path, e := filepath.Abs(options.Path)
	if e != nil {
		return nil, e
	}
	if options.Create {
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return nil, e
		}
	}
	parent, e := filepath.EvalSymlinks(filepath.Dir(path))
	if e != nil {
		return nil, e
	}
	path = filepath.Join(parent, filepath.Base(path))
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	if _, e = os.Stat(path); e != nil && !options.Create {
		return nil, fmt.Errorf("database does not exist; initialize it explicitly")
	}
	lock, e := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	wait := options.LockTimeout
	if wait == 0 {
		wait = 5 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		e = tryOwnerLock(lock)
		if e == nil {
			break
		}
		if time.Now().After(deadline) {
			lock.Close()
			return nil, errors.New("DB_BUSY: another process owns this database")
		}
		time.Sleep(25 * time.Millisecond)
	}
	a := &App{options: options, path: path, lock: lock, jobs: make(chan *job, 64), done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(a.done)
		defer lock.Close()
		defer releaseOwnerLock(lock)
		err := a.initialize()
		ready <- err
		if err != nil {
			return
		}
		defer a.db.Close()
		defer a.conn.Close()
		for request := range a.jobs {
			if request.ctx.Err() != nil {
				request.reply <- a.failure("CANCELLED", "Request cancelled before execution", nil)
				continue
			}
			request.started.Store(true)
			request.reply <- a.execute(request.ctx, request.action, request.input, request.principal)
		}
	}()
	if e = <-ready; e != nil {
		<-a.done
		return nil, e
	}
	_ = os.Chmod(path, 0600)
	return a, nil
}
func (a *App) Close() error {
	a.closeOnce.Do(func() { a.mu.Lock(); a.closing = true; close(a.jobs); a.mu.Unlock(); <-a.done })
	return nil
}
func (a *App) Call(ctx context.Context, action string, input map[string]any, p Principal) Response {
	if input == nil {
		input = record{}
	}
	input = clone(input)
	request := &job{ctx: ctx, action: action, input: input, principal: p, reply: make(chan Response, 1)}
	a.mu.RLock()
	if a.closing {
		a.mu.RUnlock()
		return Failure("SERVER_BUSY", "Server is draining; request not accepted", nil)
	}
	select {
	case a.jobs <- request:
		a.mu.RUnlock()
	default:
		a.mu.RUnlock()
		return Failure("SERVER_BUSY", "Database queue is full; request not accepted", nil)
	}
	select {
	case out := <-request.reply:
		return out
	case <-ctx.Done():
		if IsWrite(action, input) {
			out := Failure("OUTCOME_UNKNOWN", "Query the receipt using the original request_id before retrying", record{"request_id": input["request_id"]})
			out.Meta["committed"] = nil
			out.Meta["request_id"] = input["request_id"]
			return out
		}
		return Failure("CANCELLED", "Read request cancelled", nil)
	}
}

// Resolve relative to the executable, never the caller's working directory.
func bundledFTS(executable string) (string, error) {
	if !filepath.IsAbs(executable) {
		return "", errors.New("expected an absolute executable path")
	}
	path := filepath.Join(filepath.Dir(executable), "libfts.lbug_extension")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	path = filepath.ToSlash(path)
	// LOAD EXTENSION requires a literal. Reject ambiguous paths and symlinks.
	if !info.Mode().IsRegular() || strings.ContainsAny(path, "'\\") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return "", errors.New("unsafe bundled FTS extension path")
	}
	return path, nil
}

func (a *App) initialize() (err error) {
	defer func() {
		if p := recover(); p != nil {
			if a.conn != nil {
				a.conn.Close()
			}
			if a.db != nil {
				a.db.Close()
			}
			err = fmt.Errorf("database initialization failed: %v", p)
		}
	}()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	extension, err := bundledFTS(executable)
	if err != nil {
		return err
	}
	cfg := lbug.DefaultSystemConfig()
	cfg.BufferPoolSize = a.options.BufferPoolBytes
	if cfg.BufferPoolSize == 0 {
		cfg.BufferPoolSize = 256 << 20
	}
	cfg.MaxNumThreads = 2
	a.db, err = lbug.OpenDatabase(a.path, cfg)
	if err != nil {
		return err
	}
	a.conn, err = lbug.OpenConnection(a.db)
	if err != nil {
		a.db.Close()
		return err
	}
	a.conn.SetTimeout(30000)
	if a.options.Create {
		a.query("CREATE NODE TABLE IF NOT EXISTS Entity(id STRING PRIMARY KEY, kind STRING, name STRING, project STRING, environment STRING, owner STRING, scope STRING, status STRING, verification STRING, runtime_state STRING, addresses STRING[], tags STRING[], aliases STRING[], port INT64, protocol STRING, uri STRING, search_text STRING, revision INT64, record_json STRING)", nil)
		a.query("CREATE REL TABLE IF NOT EXISTS Link(FROM Entity TO Entity, id STRING, kind STRING, qualifier STRING, status STRING, revision INT64, record_json STRING)", nil)
		a.query("CREATE NODE TABLE IF NOT EXISTS Meta(id STRING PRIMARY KEY, value STRING)", nil)
		a.query("CREATE NODE TABLE IF NOT EXISTS Change(id STRING PRIMARY KEY, record_json STRING)", nil)
	}
	if extension != "" {
		a.query("LOAD EXTENSION '"+extension+"'", nil)
	} else {
		if a.options.Create {
			a.query("INSTALL fts", nil)
		}
		a.query("LOAD EXTENSION fts", nil)
	}
	a.state = state{Entities: map[string]record{}, Links: map[string]record{}, Meta: record{}, Changes: []record{}}
	for _, row := range a.query("MATCH (m:Meta) WHERE m.id='core' RETURN m.value AS value", nil) {
		a.state.Meta = decode(text(row["value"]))
	}
	if len(a.state.Meta) == 0 {
		if !a.options.Create {
			panic("missing CMDB metadata")
		}
		a.state.Meta = record{"schema_version": 1, "instance_id": randomID(), "generation": randomID(), "db_revision": 0, "index_state": "dirty", "engine_version": "0.17.0", "tokenizer_version": 1, "source_registry": record{}, "projection_secret": randomID() + randomID()}
		a.writeMeta()
	}
	require(num(a.state.Meta["schema_version"]) == 1, "INCOMPATIBLE_SCHEMA", "Unsupported database schema")
	for _, row := range a.query("MATCH (e:Entity) RETURN e.record_json AS value", nil) {
		r := decode(text(row["value"]))
		a.state.Entities[idOf(r)] = r
	}
	for _, row := range a.query("MATCH ()-[r:Link]->() RETURN r.record_json AS value", nil) {
		r := decode(text(row["value"]))
		a.state.Links[idOf(r)] = r
	}
	for _, row := range a.query("MATCH (c:Change) RETURN c.record_json AS value", nil) {
		a.state.Changes = append(a.state.Changes, decode(text(row["value"])))
	}
	if a.options.Create {
		a.rebuildIndex()
	}
	return nil
}
func (a *App) query(query string, params record) []record {
	var result *lbug.QueryResult
	var err error
	if len(params) > 0 {
		statement, e := a.conn.Prepare(query)
		if e != nil {
			if statement != nil {
				statement.Close()
			}
			panic(fmt.Errorf("storage prepare: %w", e))
		}
		defer statement.Close()
		result, err = a.conn.Execute(statement, params)
	} else {
		result, err = a.conn.Query(query)
	}
	if err != nil {
		panic(fmt.Errorf("storage query: %w", err))
	}
	defer result.Close()
	rows := []record{}
	for result.HasNext() {
		tuple, e := result.Next()
		if e != nil {
			if tuple != nil {
				tuple.Close()
			}
			panic(e)
		}
		row, e := tuple.GetAsMap()
		tuple.Close()
		if e != nil {
			panic(e)
		}
		rows = append(rows, row)
	}
	return rows
}
func (a *App) writeMeta() {
	a.query("MERGE (m:Meta {id:'core'}) SET m.value=$value", record{"value": js(a.state.Meta)})
}
func (a *App) rebuildIndex() {
	// FTS is derived data. A failed rebuild leaves the committed dirty flag intact.
	a.state.Meta["index_state"] = "dirty"
	a.writeMeta()
	indexes := a.query("CALL SHOW_INDEXES() RETURN *", nil)
	for _, r := range indexes {
		if text(r["index_name"]) == "entity_search" || text(r["indexName"]) == "entity_search" || text(r["index name"]) == "entity_search" {
			a.query("CALL DROP_FTS_INDEX('Entity','entity_search')", nil)
			break
		}
	}
	a.query("CALL CREATE_FTS_INDEX('Entity','entity_search',['search_text'],stemmer := 'none')", nil)
	next := clone(a.state.Meta)
	next["index_state"] = "ready"
	a.query("MERGE (m:Meta {id:'core'}) SET m.value=$value", record{"value": js(next)})
	a.state.Meta = next
}
func (a *App) meta() record {
	return record{"instance_id": a.state.Meta["instance_id"], "generation": a.state.Meta["generation"], "db_revision": a.state.Meta["db_revision"], "index_state": a.state.Meta["index_state"], "committed": false}
}
func (a *App) success(data any) Response {
	return Response{SchemaVersion: 1, OK: true, Data: data, Meta: a.meta()}
}
func (a *App) failure(code, message string, details any) Response {
	r := Failure(code, message, details)
	r.Meta = a.meta()
	return r
}
func decode(s string) record {
	var out record
	if e := json.Unmarshal([]byte(s), &out); e != nil {
		panic("invalid stored record")
	}
	return out
}
