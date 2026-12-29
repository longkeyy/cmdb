package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"devops.local/cmdb/internal/core"
)

func buildCommand(o options, in io.Reader) (string, map[string]any, error) {
	words := o.words
	input := map[string]any{}
	if path := o.get("file"); path != "" {
		reader := in
		if path != "-" {
			f, err := os.Open(path)
			if err != nil {
				return "", nil, errors.New("cannot open JSON input file")
			}
			defer f.Close()
			reader = f
		}
		d := json.NewDecoder(io.LimitReader(reader, (2<<20)+1))
		d.UseNumber()
		if err := d.Decode(&input); err != nil || input == nil {
			return "", nil, errors.New("input file must contain one JSON object")
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			return "", nil, errors.New("input file must contain one JSON object")
		}
	}
	command := words[0]
	arg := func(index int) string {
		if len(words) > index {
			return words[index]
		}
		return ""
	}
	set := func(key string, value any) error {
		if old, ok := input[key]; ok {
			a, _ := json.Marshal(old)
			b, _ := json.Marshal(value)
			if string(a) != string(b) {
				return fmt.Errorf("--%s conflicts with the JSON input", key)
			}
		}
		input[key] = value
		return nil
	}
	flag := func(key, target string) error {
		if !o.has(key) {
			return nil
		}
		var value any = o.get(key)
		if target == "if_revision" || target == "target_if_revision" || target == "if_db_revision" || target == "limit" || target == "depth" {
			n, err := strconv.ParseInt(o.get(key), 10, 64)
			if err != nil || n < 0 {
				return fmt.Errorf("--%s must be a nonnegative integer", key)
			}
			value = json.Number(strconv.FormatInt(n, 10))
		}
		return set(target, value)
	}
	if err := flag("if-generation", "expected_generation"); err != nil {
		return "", nil, err
	}
	if err := flag("request-id", "request_id"); err != nil {
		return "", nil, err
	}
	if err := flag("if-db-revision", "if_db_revision"); err != nil {
		return "", nil, err
	}
	for _, key := range []string{"limit", "cursor", "depth", "direction", "kind", "scope", "section"} {
		if err := flag(key, key); err != nil {
			return "", nil, err
		}
	}
	if o.has("fields") {
		input["fields"] = strings.Split(o.get("fields"), ",")
	}
	if o.has("include-deprecated") {
		input["include_deprecated"] = o.truth("include-deprecated")
	}
	if values := o.flags["where"]; len(values) > 0 {
		if _, ok := input["filters"]; ok {
			return "", nil, errors.New("--where cannot replace filters already present in JSON")
		}
		filters := []any{}
		for _, value := range values {
			pair := strings.SplitN(value, "=", 2)
			if len(pair) != 2 || pair[0] == "" {
				return "", nil, errors.New("--where accepts registered-field=value")
			}
			filters = append(filters, map[string]any{"field": pair[0], "op": "eq", "value": pair[1]})
		}
		input["filters"] = filters
	}
	action := ""
	switch command {
	case "schema":
		action = "get_schema"
	case "help":
		if arg(1) != "recipes" {
			return "", nil, errors.New("use cmdb help recipes or cmdb --help")
		}
		action = "get_schema"
		input["section"] = "recipes"
	case "status", "doctor":
		action = command
	case "search":
		action = "search_entities"
		if arg(1) != "" {
			if err := set("query", strings.Join(words[1:], " ")); err != nil {
				return "", nil, err
			}
		}
	case "entity", "relation":
		verb := arg(1)
		singular := command
		plural := "entities"
		if singular == "relation" {
			plural = "relations"
		}
		if verb == "patch" {
			verb = "update"
		}
		if verb == "retire" {
			verb = "delete"
		}
		id := arg(2)
		if id == "" {
			id = o.get("id")
		}
		if o.has("if-revision") {
			if err := flag("if-revision", "if_revision"); err != nil {
				return "", nil, err
			}
		}
		switch verb {
		case "get", "delete", "update":
			if id == "" {
				if v, ok := input["id"].(string); ok {
					id = v
				}
			}
			if id == "" {
				return "", nil, errors.New("an exact stable ID is required")
			}
			if err := set("id", id); err != nil {
				return "", nil, err
			}
			action = verb + "_" + singular
			if verb == "update" {
				if _, ok := input["patch"]; !ok {
					if _, replace := input["replacement"]; !replace {
						patch := map[string]any{}
						for k, v := range input {
							if k != "id" && !isInputMeta(k) {
								patch[k] = v
								delete(input, k)
							}
						}
						input["patch"] = patch
					}
				}
			}
		case "list":
			action = "list_" + plural
			if singular == "relation" {
				for key, target := range map[string]string{"from": "from_id", "to": "to_id", "type": "kind"} {
					if err := flag(key, target); err != nil {
						return "", nil, err
					}
				}
			}
		case "create", "upsert":
			value := map[string]any{}
			if nested, ok := input[singular].(map[string]any); ok {
				value = nested
			} else {
				for k, v := range input {
					if !isInputMeta(k) {
						value[k] = v
						delete(input, k)
					}
				}
			}
			for flagName, key := range map[string]string{"id": "id", "kind": "kind", "name": "name", "scope": "scope"} {
				if o.has(flagName) {
					if old, ok := value[key]; ok && old != o.get(flagName) {
						return "", nil, fmt.Errorf("--%s conflicts with JSON", flagName)
					}
					value[key] = o.get(flagName)
				}
			}
			if o.has("address") {
				addresses := []string{}
				for _, a := range o.flags["address"] {
					addresses = append(addresses, strings.Split(a, ",")...)
				}
				value["addresses"] = addresses
			}
			if singular == "relation" {
				for flagName, key := range map[string]string{"from": "from_id", "to": "to_id", "type": "kind"} {
					if o.has(flagName) {
						value[key] = o.get(flagName)
					}
				}
			}
			if verb == "upsert" {
				action = "apply_changes"
				operation := map[string]any{"op": singular + ".upsert", singular: value}
				if revision, ok := input["if_revision"]; ok {
					operation["if_revision"] = revision
					delete(input, "if_revision")
				}
				input["operations"] = []any{operation}
			} else {
				action = "create_" + singular
				if singular == "entity" {
					input["entity"] = value
				} else {
					for k, v := range value {
						input[k] = v
					}
				}
			}
		default:
			return "", nil, errors.New("use entity/relation create, get, list, update, delete or upsert")
		}
	case "apply":
		action = "apply_changes"
		if o.truth("dry-run") {
			action = "preview_changes"
		}
		if o.has("if-revision") {
			if err := flag("if-revision", "if_db_revision"); err != nil {
				return "", nil, err
			}
		}
	case "graph":
		action = "get_graph"
		mode := arg(1)
		if mode == "impact" {
			return "", nil, errors.New("impact is not a verified capability; use bounded neighbors or path")
		}
		if mode != "neighbors" && mode != "path" {
			return "", nil, errors.New("graph supports neighbors and path")
		}
		input["mode"] = mode
		if mode == "neighbors" {
			input["entity_id"] = arg(2)
		} else {
			input["from_id"] = arg(2)
			input["to_id"] = arg(3)
		}
		types := o.get("types")
		if types == "" {
			types = strings.Join(o.flags["type"], ",")
		}
		if types != "" {
			input["types"] = strings.Split(types, ",")
		}
	case "topology":
		action = "get_topology"
		if err := flag("view", "view"); err != nil {
			return "", nil, err
		}
		if _, ok := input["view"]; !ok {
			input["view"] = "overview"
		}
		if err := flag("root", "root_id"); err != nil {
			return "", nil, err
		}
		filters := map[string]any{}
		for _, key := range []string{"project", "environment"} {
			if o.has(key) {
				filters[key] = o.get(key)
			}
		}
		if len(filters) > 0 {
			input["filters"] = filters
		}
	case "host":
		switch arg(1) {
		case "inspect":
			action = "inspect_host"
			if id := o.get("id"); id != "" {
				input["host_id"] = id
			} else if arg(2) != "" {
				input["host_id"] = arg(2)
			}
			if err := flag("address", "address"); err != nil {
				return "", nil, err
			}
		case "register":
			action = "register_host"
			if o.has("dry-run") {
				input["dry_run"] = o.truth("dry-run")
			}
		default:
			return "", nil, errors.New("host supports inspect and register")
		}
	case "service":
		switch arg(1) {
		case "inspect":
			action = "inspect_service"
			input["service_id"] = arg(2)
		case "move":
			action = "move_service"
			for key, target := range map[string]string{"service": "service_id", "source-relation": "source_relation_id", "target-host": "target_host_id", "if-revision": "if_revision", "target-if-revision": "target_if_revision"} {
				if err := flag(key, target); err != nil {
					return "", nil, err
				}
			}
			if o.has("dry-run") {
				input["dry_run"] = o.truth("dry-run")
			}
		default:
			return "", nil, errors.New("service supports inspect and move")
		}
	case "changes":
		action = "get_changes"
		if err := flag("id", "entity_id"); err != nil {
			return "", nil, err
		}
	default:
		return "", nil, fmt.Errorf("unknown command %q; use cmdb --help", command)
	}
	return action, input, nil
}
func isInputMeta(key string) bool {
	return key == "expected_generation" || key == "request_id" || key == "if_revision" || key == "if_db_revision" || key == "schema_version"
}

func mermaid(response core.Response) ([]byte, error) {
	b, _ := json.Marshal(response.Data)
	var graph struct {
		Nodes []map[string]any `json:"nodes"`
		Edges []map[string]any `json:"edges"`
	}
	if json.Unmarshal(b, &graph) != nil || graph.Nodes == nil {
		return nil, errors.New("mermaid output requires graph/topology nodes and edges")
	}
	var builder strings.Builder
	builder.WriteString("flowchart LR\n")
	ids := map[string]string{}
	for index, node := range graph.Nodes {
		id, _ := node["id"].(string)
		if id == "" {
			continue
		}
		alias := fmt.Sprintf("n%d", index)
		ids[id] = alias
		name, _ := node["name"].(string)
		if name == "" {
			name = id
		}
		name = strings.ReplaceAll(name, "\"", "&quot;")
		name = strings.ReplaceAll(name, "\n", " ")
		name = strings.ReplaceAll(name, "<", "&lt;")
		name = strings.ReplaceAll(name, ">", "&gt;")
		fmt.Fprintf(&builder, "  %s[\"%s\"]\n", alias, name)
	}
	for _, edge := range graph.Edges {
		from, _ := edge["from_id"].(string)
		to, _ := edge["to_id"].(string)
		kind, _ := edge["kind"].(string)
		if ids[from] == "" || ids[to] == "" {
			continue
		}
		for _, bad := range []string{"|", "\n", "\r", "\"", "<", ">"} {
			kind = strings.ReplaceAll(kind, bad, " ")
		}
		fmt.Fprintf(&builder, "  %s -->|%s| %s\n", ids[from], kind, ids[to])
	}
	return []byte(builder.String()), nil
}
