package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"devops.local/cmdb/internal/core"
	"devops.local/cmdb/internal/migrate"
)

// Maintenance is deliberately absent from HTTP and MCP. Every DB operation
// below takes the same owner lock as serve and standalone commands.
func RunMaintenance(ctx context.Context, command string, args []string, flags map[string][]string) core.Response {
	get := func(key string) string {
		if a := flags[key]; len(a) > 0 {
			return a[len(a)-1]
		}
		return ""
	}
	bad := func(err error) core.Response { return core.Failure("MAINTENANCE_FAILED", err.Error(), nil) }
	principal := core.Principal{ID: "local:" + os.Getenv("USER"), Role: "editor", Transport: "local", ClientKind: "cli"}
	switch command {
	case "migrate":
		if len(args) != 1 {
			return bad(errors.New("use migrate plan or migrate apply"))
		}
		target := get("target")
		if target == "" {
			return bad(errors.New("--target is required"))
		}
		if args[0] == "plan" {
			var manifest migrate.Manifest
			if get("sources") != "" {
				if get("markdown") != "" || get("inventory") != "" {
					return bad(errors.New("--sources cannot be combined with shorthand source flags"))
				}
				m, e := migrate.ReadManifest(get("sources"))
				if e != nil {
					return bad(e)
				}
				manifest = m
			} else {
				if get("markdown") == "" {
					return bad(errors.New("--sources or --markdown is required"))
				}
				manifest.Sources = append(manifest.Sources, migrate.Source{ID: "devops", Path: get("markdown"), Kind: "markdown", Project: "devops"})
				if get("inventory") != "" {
					manifest.Sources = append(manifest.Sources, migrate.Source{ID: "devops-inventory", Path: get("inventory"), Kind: "inventory", Project: "devops"})
				}
			}
			if get("out") == "" {
				return bad(errors.New("--out private-directory is required"))
			}
			p, e := migrate.Build(manifest, target)
			if e != nil {
				return bad(e)
			}
			if e = migrate.WritePlan(get("out"), p); e != nil {
				return bad(e)
			}
			return core.Response{SchemaVersion: 1, OK: true, Data: map[string]any{"plan": filepath.Join(get("out"), "plan.json"), "plan_hash": p.PlanHash, "coverage_sections": len(p.Coverage), "conflicts": p.Conflicts, "counts": p.Candidate["manifest"], "target": p.Target}, Meta: map[string]any{"committed": false}}
		}
		if args[0] != "apply" || get("plan") == "" {
			return bad(errors.New("migrate apply requires --plan"))
		}
		p, e := migrate.ReadPlan(get("plan"))
		if e != nil {
			return bad(e)
		}
		if e = migrate.Verify(p, target); e != nil {
			return bad(e)
		}
		_, statErr := os.Stat(target)
		app, e := core.Open(core.Options{Path: target, Create: os.IsNotExist(statErr)})
		if e != nil {
			return bad(e)
		}
		defer app.Close()
		// Recheck hashes under the target lock so a stale plan cannot be installed.
		if e = migrate.Verify(p, target); e != nil {
			return bad(e)
		}
		return app.Call(ctx, "migration_apply", map[string]any{"plan_hash": p.PlanHash, "candidate": p.Candidate}, principal)
	case "export", "reindex":
		if get("db") == "" {
			return bad(errors.New("--db is required"))
		}
		app, e := core.Open(core.Options{Path: get("db"), ReadOnly: get("read-only") == "true"})
		if e != nil {
			return bad(e)
		}
		defer app.Close()
		if command == "reindex" {
			return app.Call(ctx, "reindex", nil, principal)
		}
		if get("out") == "" {
			return bad(errors.New("--out snapshot-directory is required"))
		}
		if get("format") != "" && get("format") != "jsonl" {
			return bad(errors.New("snapshot format is jsonl"))
		}
		r := app.Call(ctx, "export_snapshot", nil, principal)
		if !r.OK {
			return r
		}
		if e = writeSnapshot(get("out"), r.Data); e != nil {
			return bad(e)
		}
		r.Data = map[string]any{"snapshot": get("out"), "format": "jsonl"}
		return r
	case "restore":
		from := get("from")
		if from == "" {
			from = get("file")
		}
		target := get("target")
		if target == "" {
			target = get("db")
		}
		if from == "" || target == "" {
			return bad(errors.New("restore requires --from snapshot-directory and --target new-database"))
		}
		if _, e := os.Stat(target); !os.IsNotExist(e) {
			return bad(errors.New("restore target must not exist"))
		}
		payload, e := readSnapshot(from)
		if e != nil {
			return bad(e)
		}
		app, e := core.Open(core.Options{Path: target, Create: true})
		if e != nil {
			return bad(e)
		}
		defer app.Close()
		return app.Call(ctx, "import_snapshot", map[string]any{"snapshot": payload}, principal)
	}
	return bad(errors.New("unknown maintenance command"))
}
func writeSnapshot(dir string, data any) error {
	if _, e := os.Stat(dir); !os.IsNotExist(e) {
		return errors.New("snapshot directory must not exist")
	}
	if e := os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		return e
	}
	temp, e := os.MkdirTemp(filepath.Dir(dir), ".cmdb-snapshot-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	b, _ := json.Marshal(data)
	var snapshot map[string]any
	if json.Unmarshal(b, &snapshot) != nil {
		return errors.New("invalid snapshot")
	}
	fileHashes := map[string]any{}
	for _, section := range []string{"entities", "relations", "changes"} {
		var out strings.Builder
		for _, row := range snapshot[section].([]any) {
			line, e := json.Marshal(row)
			if e != nil {
				return e
			}
			out.Write(line)
			out.WriteByte('\n')
		}
		name := section + ".jsonl"
		contents := []byte(out.String())
		if e = migrate.PrivateWrite(filepath.Join(temp, name), contents); e != nil {
			return e
		}
		h := sha256.Sum256(contents)
		fileHashes[name] = hex.EncodeToString(h[:])
	}
	metadata, e := json.Marshal(snapshot["metadata"])
	if e != nil {
		return e
	}
	if e = migrate.PrivateWrite(filepath.Join(temp, "metadata.json"), metadata); e != nil {
		return e
	}
	h := sha256.Sum256(metadata)
	fileHashes["metadata.json"] = hex.EncodeToString(h[:])
	manifest := snapshot["manifest"].(map[string]any)
	manifest["file_checksums"] = fileHashes
	if e = migrate.PrivateJSON(filepath.Join(temp, "manifest.json"), manifest); e != nil {
		return e
	}
	return os.Rename(temp, dir)
}
func readSnapshot(dir string) (map[string]any, error) {
	b, e := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if e != nil {
		return nil, errors.New("cannot read snapshot manifest")
	}
	var manifest map[string]any
	if json.Unmarshal(b, &manifest) != nil {
		return nil, errors.New("invalid snapshot manifest")
	}
	hashes, ok := manifest["file_checksums"].(map[string]any)
	if !ok {
		return nil, errors.New("snapshot file checksums missing")
	}
	result := map[string]any{"manifest": manifest}
	for _, name := range []string{"entities.jsonl", "relations.jsonl", "changes.jsonl", "metadata.json"} {
		b, e = os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			return nil, errors.New("cannot read snapshot section")
		}
		h := sha256.Sum256(b)
		if hashes[name] != hex.EncodeToString(h[:]) {
			return nil, errors.New("CHECKSUM_MISMATCH: snapshot file changed")
		}
		if name == "metadata.json" {
			var value any
			if json.Unmarshal(b, &value) != nil {
				return nil, errors.New("invalid snapshot metadata")
			}
			result["metadata"] = value
			continue
		}
		rows := []any{}
		decoder := json.NewDecoder(bytes.NewReader(b))
		for {
			var row map[string]any
			err := decoder.Decode(&row)
			if err == io.EOF {
				break
			}
			if err != nil || row == nil {
				return nil, errors.New("invalid snapshot JSONL")
			}
			rows = append(rows, row)
		}
		result[strings.TrimSuffix(name, ".jsonl")] = rows
	}
	return result, nil
}
