package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

type viewToken struct {
	Purpose     string `json:"purpose"`
	Instance    string `json:"instance"`
	Generation  string `json:"generation"`
	Revision    int64  `json:"revision"`
	Fingerprint string `json:"fingerprint"`
	Offset      int    `json:"offset,omitempty"`
	Selector    record `json:"selector,omitempty"`
	Version     int    `json:"version"`
}

func (a *App) signToken(purpose, fingerprint string, offset int, selector record) string {
	p := viewToken{Purpose: purpose, Instance: text(a.state.Meta["instance_id"]), Generation: text(a.state.Meta["generation"]), Revision: num(a.state.Meta["db_revision"]), Fingerprint: fingerprint, Offset: offset, Selector: selector, Version: 1}
	b, _ := json.Marshal(p)
	mac := hmac.New(sha256.New, []byte(text(a.state.Meta["projection_secret"])))
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func (a *App) readToken(token, purpose, fingerprint, staleCode string) viewToken {
	pieces := strings.Split(token, ".")
	require(len(pieces) == 2 && len(token) < 16384, "INVALID_INPUT", "Malformed view reference or cursor")
	b, err := base64.RawURLEncoding.DecodeString(pieces[0])
	require(err == nil, "INVALID_INPUT", "Malformed view reference or cursor")
	sig, err := base64.RawURLEncoding.DecodeString(pieces[1])
	require(err == nil, "INVALID_INPUT", "Malformed view reference or cursor")
	mac := hmac.New(sha256.New, []byte(text(a.state.Meta["projection_secret"])))
	mac.Write(b)
	require(hmac.Equal(sig, mac.Sum(nil)), "INVALID_INPUT", "View reference integrity check failed")
	var p viewToken
	err = json.Unmarshal(b, &p)
	require(err == nil && p.Version == 1 && p.Purpose == purpose && p.Offset >= 0, "INVALID_INPUT", "Reference belongs to a different view")
	require(p.Instance == text(a.state.Meta["instance_id"]) && p.Generation == text(a.state.Meta["generation"]) && p.Revision == num(a.state.Meta["db_revision"]), staleCode, "Database changed; refresh the original query rather than reuse stale view state")
	if fingerprint != "" {
		require(p.Fingerprint == fingerprint, "INVALID_INPUT", "Cursor belongs to another query or view")
	}
	return p
}

type typedFilter struct {
	Field  string
	Value  any
	Array  bool
	Native string
}

func registeredFilters(input any, link bool) []typedFilter {
	if input == nil {
		return nil
	}
	values := array(input)
	require(values != nil && len(values) <= 32, "INVALID_INPUT", "filters must contain at most32 typed equality filters")
	result := []typedFilter{}
	for _, value := range values {
		f := obj(value)
		require(f != nil && len(f) == 3 && text(f["op"]) == "eq", "INVALID_INPUT", "Filters require field, op=eq and value")
		field := text(f["field"])
		require(field != "", "INVALID_INPUT", "Filter field is required")
		allowed := entityFields
		if link {
			allowed = linkFields
		}
		allowed = append(append([]string{}, allowed...), "revision", "created_at", "updated_at", "source_id")
		isAttribute := strings.HasPrefix(field, "attributes.") && contains(attributeFields, strings.TrimPrefix(field, "attributes."))
		require((contains(allowed, field) && !contains([]string{"attributes", "evidence"}, field)) || isAttribute, "INVALID_INPUT", "Filter field is not registered", record{"field": field})
		v := f["value"]
		filter := typedFilter{Field: field, Value: v, Array: contains([]string{"aliases", "addresses", "tags"}, field)}
		if field == "port" || field == "revision" {
			if v != nil {
				switch n := v.(type) {
				case string:
					i, err := strconv.ParseInt(n, 10, 64)
					require(err == nil, "INVALID_INPUT", "Integer filter value required")
					filter.Value = i
				case float64:
					require(n == math.Trunc(n), "INVALID_INPUT", "Integer filter value required")
					filter.Value = int64(n)
				case json.Number:
					i, err := n.Int64()
					require(err == nil, "INVALID_INPUT", "Integer filter value required")
					filter.Value = i
				case int, int64:
					filter.Value = num(n)
				default:
					fail("INVALID_INPUT", "Integer filter value required")
				}
			}
		} else if !isAttribute && v != nil {
			if filter.Array {
				if _, ok := v.(string); !ok {
					a := array(v)
					require(a != nil, "INVALID_INPUT", "Array filter accepts an item string or a string array")
					for _, entry := range a {
						_, ok := entry.(string)
						require(ok, "INVALID_INPUT", "Array filter values must be strings")
					}
					filter.Value = stringsOf(v)
				}
			} else {
				_, ok := v.(string)
				require(ok, "INVALID_INPUT", "String filter value required")
			}
		}
		if !link && contains([]string{"id", "kind", "name", "project", "environment", "owner", "scope", "status", "verification", "runtime_state", "addresses", "tags", "aliases", "port", "protocol", "uri", "revision"}, field) {
			filter.Native = "e." + field
		}
		if link {
			switch field {
			case "from_id":
				filter.Native = "f.id"
			case "to_id":
				filter.Native = "t.id"
			case "id", "kind", "qualifier", "status", "revision":
				filter.Native = "r." + field
			}
		}
		result = append(result, filter)
	}
	return result
}
func fieldValue(r record, field string) any {
	if strings.HasPrefix(field, "attributes.") {
		return obj(r["attributes"])[strings.TrimPrefix(field, "attributes.")]
	}
	return r[field]
}
func matchesFilters(r record, filters []typedFilter) bool {
	for _, f := range filters {
		v := fieldValue(r, f.Field)
		if f.Array {
			if item, ok := f.Value.(string); ok {
				if !contains(stringsOf(v), item) {
					return false
				}
				continue
			}
		}
		if f.Field == "port" || f.Field == "revision" {
			if v == nil || f.Value == nil {
				if v != nil || f.Value != nil {
					return false
				}
			} else if num(v) != num(f.Value) {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(clone[any](v), clone[any](f.Value)) {
			return false
		}
	}
	return true
}
func allowedInput(in record, keys ...string) {
	for k := range in {
		require(contains(keys, k), "INVALID_INPUT", "Unknown or unrelated query parameter", record{"field": k})
	}
}
func outputFields(fields any, link bool) []string {
	if fields == nil {
		return nil
	}
	list := stringsOf(fields)
	require(array(fields) != nil && len(list) > 0 && len(list) <= 40, "INVALID_INPUT", "fields must be a nonempty bounded array")
	allowed := entityFields
	if link {
		allowed = linkFields
	}
	allowed = append(append([]string{}, allowed...), "revision", "created_at", "updated_at", "source_id")
	for _, field := range list {
		require(contains(allowed, field), "INVALID_INPUT", "Output field is not registered", record{"field": field})
	}
	if !contains(list, "id") {
		list = append(list, "id")
	}
	return list
}

func (a *App) list(action string, in record) Response {
	allowedInput(in, "kind", "filters", "fields", "limit", "cursor", "include_deprecated", "from_id", "to_id", "qualifier", "query")
	link := action == "list_relations"
	if !link {
		require(in["from_id"] == nil && in["to_id"] == nil && in["qualifier"] == nil, "INVALID_INPUT", "Relation selectors are not entity parameters")
	}
	search := action == "search_entities"
	if !search {
		require(in["query"] == nil, "INVALID_INPUT", "Keyword query is only accepted by search")
	}
	kind := text(in["kind"])
	if kind != "" {
		registered := kinds
		if link {
			registered = relationKinds
		}
		require(contains(registered, kind), "INVALID_INPUT", "Unknown kind")
	}
	filters := registeredFilters(in["filters"], link)
	for _, field := range []string{"from_id", "to_id", "qualifier"} {
		if v, ok := in[field]; ok {
			require(link, "INVALID_INPUT", "Relation selector used for entities")
			extra := registeredFilters([]any{record{"field": field, "op": "eq", "value": v}}, true)
			filters = append(filters, extra...)
		}
	}
	if kind != "" {
		filters = append(filters, registeredFilters([]any{record{"field": "kind", "op": "eq", "value": kind}}, link)...)
	}
	include := flag(in["include_deprecated"])
	for _, f := range filters {
		if f.Field == "status" && f.Value == "deprecated" {
			require(include, "INVALID_INPUT", "status=deprecated requires include_deprecated=true")
		}
	}
	fields := outputFields(in["fields"], link)
	size := limit(in["limit"], 20, 200)
	fingerprint := hash(record{"action": action, "filters": filters, "fields": fields, "include_deprecated": include, "query": in["query"]})
	offset := 0
	if cursor := text(in["cursor"]); cursor != "" {
		offset = a.readToken(cursor, "list", fingerprint, "CURSOR_STALE").Offset
	}
	scores := map[string]float64{}
	ids := []string{}
	if search {
		query := strings.TrimSpace(text(in["query"]))
		require(query != "" && len(query) <= 1024, "INVALID_INPUT", "Search requires a nonempty bounded query")
		require(text(a.state.Meta["index_state"]) == "ready", "INDEX_NOT_READY", "Full-text search is not ready; use exact get/list or offline reindex")
		tokens := tokenize(query)
		require(tokens != "", "INVALID_INPUT", "Query contains no searchable characters")
		for _, row := range a.query("CALL QUERY_FTS_INDEX('Entity','entity_search',$query) RETURN node.id AS id, score AS score", record{"query": tokens}) {
			id := text(row["id"])
			if id != "" {
				scores[id] = numberFloat(row["score"])
			}
		}
		needle := strings.ToLower(query)
		for id, r := range a.state.Entities {
			exact := strings.EqualFold(id, query) || strings.EqualFold(text(r["name"]), query) || strings.EqualFold(text(r["uri"]), query)
			for _, value := range append(stringsOf(r["aliases"]), stringsOf(r["addresses"])...) {
				if strings.ToLower(value) == needle {
					exact = true
				}
			}
			if exact {
				scores[id] = 1e12 + scores[id]
			}
		}
		for id := range scores {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			if scores[ids[i]] != scores[ids[j]] {
				return scores[ids[i]] > scores[ids[j]]
			}
			return ids[i] < ids[j]
		})
	} else {
		where := []string{}
		params := record{}
		prefix := "e"
		query := "MATCH (e:Entity)"
		if link {
			prefix = "r"
			query = "MATCH (f:Entity)-[r:Link]->(t:Entity)"
		}
		if !include {
			where = append(where, prefix+".status <> 'deprecated'")
		}
		for index, f := range filters {
			if f.Native == "" {
				continue
			}
			key := fmt.Sprintf("v%d", index)
			if f.Value == nil {
				if f.Array {
					continue
				} // nullable JSON arrays are post-filtered; native storage uses typed empty arrays
				where = append(where, f.Native+" IS NULL")
				continue
			}
			params[key] = f.Value
			if f.Array {
				if _, ok := f.Value.(string); ok {
					where = append(where, "$"+key+" IN "+f.Native)
					continue
				}
				if len(stringsOf(f.Value)) == 0 {
					delete(params, key)
					where = append(where, f.Native+" = CAST([] AS STRING[])")
					continue
				}
			}
			where = append(where, f.Native+" = $"+key)
		}
		if len(where) > 0 {
			query += " WHERE " + strings.Join(where, " AND ")
		}
		query += " RETURN " + prefix + ".id AS id ORDER BY " + prefix + ".id"
		for _, row := range a.query(query, params) {
			ids = append(ids, text(row["id"]))
		}
	}
	table := a.state.Entities
	if link {
		table = a.state.Links
	}
	matching := []record{}
	for _, id := range ids {
		r := table[id]
		if r == nil || (!include && !active(r)) || !matchesFilters(r, filters) {
			continue
		}
		matching = append(matching, r)
	}
	require(offset <= len(matching), "INVALID_INPUT", "Cursor offset is outside the query")
	end := offset + size
	if end > len(matching) {
		end = len(matching)
	}
	items := []any{}
	for _, r := range matching[offset:end] {
		if fields == nil {
			items = append(items, clone(r))
		} else {
			items = append(items, clone(pick(r, fields)))
		}
	}
	var next any
	if end < len(matching) {
		next = a.signToken("list", fingerprint, end, nil)
	}
	response := a.success(record{"items": items, "next_cursor": next, "has_more": next != nil, "total": len(matching), "count_kind": "exact"})
	response.Meta["next_cursor"] = next
	response.Meta["total"] = len(matching)
	response.Meta["truncated"] = false
	return response
}
func numberFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	default:
		return float64(num(v))
	}
}

type graphBudget struct{ Nodes, Edges, Paths int }

func readBudget(input any, overview bool) graphBudget {
	limits := obj(input)
	if input != nil {
		require(limits != nil, "INVALID_INPUT", "limits must be an object")
	}
	allowedInput(limits, "max_nodes", "max_edges", "max_paths", "nodes", "edges", "paths")
	get := func(long, short string) any {
		if v, ok := limits[long]; ok {
			require(limits[short] == nil, "INVALID_INPUT", "Duplicate budget names")
			return v
		}
		return limits[short]
	}
	if overview {
		return graphBudget{limit(get("max_nodes", "nodes"), 50, 120), limit(get("max_edges", "edges"), 100, 240), limit(get("max_paths", "paths"), 20, 50)}
	}
	return graphBudget{limit(get("max_nodes", "nodes"), 100, 200), limit(get("max_edges", "edges"), 200, 400), limit(get("max_paths", "paths"), 20, 50)}
}
func (a *App) adjacency(direction string, types []string) map[string][]record {
	adj := map[string][]record{}
	for _, id := range sortedKeys(a.state.Links) {
		e := a.state.Links[id]
		if !active(e) || !active(a.state.Entities[text(e["from_id"])]) || !active(a.state.Entities[text(e["to_id"])]) || len(types) > 0 && !contains(types, text(e["kind"])) {
			continue
		}
		if direction != "in" {
			adj[text(e["from_id"])] = append(adj[text(e["from_id"])], e)
		}
		if direction != "out" && text(e["to_id"]) != text(e["from_id"]) {
			adj[text(e["to_id"])] = append(adj[text(e["to_id"])], e)
		}
	}
	return adj
}
func otherEndpoint(e record, current string) string {
	if text(e["from_id"]) == current {
		return text(e["to_id"])
	}
	return text(e["from_id"])
}
func graphResult(nodes map[string]record, edges map[string]record, paths []any, truncated bool) record {
	ns, es := []any{}, []any{}
	for _, id := range sortedKeys(nodes) {
		ns = append(ns, clone(nodes[id]))
	}
	for _, id := range sortedKeys(edges) {
		es = append(es, clone(edges[id]))
	}
	return record{"nodes": ns, "edges": es, "paths": paths, "truncated": truncated, "returned_nodes": len(ns), "returned_edges": len(es)}
}
func (a *App) walk(root string, depth int, direction string, types []string, budget graphBudget) record {
	require(active(a.state.Entities[root]), "NOT_FOUND", "A non-retired graph root is required")
	nodes, edges := map[string]record{root: a.state.Entities[root]}, map[string]record{}
	frontier := []string{root}
	seenDepth := map[string]int{root: 0}
	truncated := false
	adj := a.adjacency(direction, types)
	for level := 0; level < depth && len(frontier) > 0; level++ {
		next := []string{}
		for _, id := range frontier {
			for _, e := range adj[id] {
				other := otherEndpoint(e, id)
				if edges[idOf(e)] == nil && len(edges) >= budget.Edges {
					truncated = true
					continue
				}
				if nodes[other] == nil {
					if len(nodes) >= budget.Nodes {
						truncated = true
						continue
					}
					nodes[other] = a.state.Entities[other]
				}
				if edges[idOf(e)] == nil {
					if len(edges) >= budget.Edges {
						truncated = true
						continue
					}
					edges[idOf(e)] = e
				}
				if _, seen := seenDepth[other]; !seen {
					seenDepth[other] = level + 1
					next = append(next, other)
				}
			}
		}
		frontier = next
	}
	return graphResult(nodes, edges, []any{}, truncated)
}
func (a *App) graph(in record) Response {
	allowedInput(in, "mode", "entity_id", "root_id", "id", "from_id", "to_id", "direction", "types", "depth", "limits", "include_deprecated")
	if historical, exists := in["include_deprecated"]; exists {
		require(historical == false, "INVALID_INPUT", "Historical graph traversal is unavailable; omit include_deprecated or set it false")
	}
	root := text(in["entity_id"])
	for _, alias := range []string{"root_id", "id"} {
		if value, exists := in[alias]; exists {
			name := text(value)
			require(name != "" && (root == "" || root == name), "INVALID_INPUT", "Graph root aliases must identify the same nonempty entity ID")
			root = name
		}
	}
	mode := text(in["mode"])
	require(mode == "neighbors" || mode == "path", "INVALID_INPUT", "Graph mode must be neighbors or path; impact is not a published capability")
	direction := text(in["direction"])
	if direction == "" {
		direction = "out"
	}
	require(contains([]string{"out", "in", "both"}, direction), "INVALID_INPUT", "Invalid graph direction")
	types := stringsOf(in["types"])
	if in["types"] != nil {
		require(array(in["types"]) != nil, "INVALID_INPUT", "types must be an array")
		for _, kind := range types {
			require(contains(relationKinds, kind), "INVALID_INPUT", "Unknown relation kind")
		}
	}
	depth := limit(in["depth"], 2, 5)
	budget := readBudget(in["limits"], false)
	var data record
	if mode == "neighbors" {
		require(in["from_id"] == nil && in["to_id"] == nil && root != "", "INVALID_INPUT", "Neighbors requires entity_id and rejects path selectors")
		data = a.walk(root, depth, direction, types, budget)
		data["root_id"] = root
	} else {
		require(root == "" && text(in["from_id"]) != "" && text(in["to_id"]) != "", "INVALID_INPUT", "Path requires from_id and to_id and rejects root selectors")
		from, to := text(in["from_id"]), text(in["to_id"])
		require(active(a.state.Entities[from]) && active(a.state.Entities[to]), "NOT_FOUND", "Both path endpoints must be recorded non-retired entities")
		data = a.paths(from, to, depth, direction, types, budget)
	}
	data["mode"] = mode
	data["direction"] = direction
	data["depth"] = depth
	response := a.success(data)
	response.Meta["truncated"] = data["truncated"]
	return response
}
func (a *App) paths(from, to string, depth int, direction string, types []string, budget graphBudget) record {
	adj := a.adjacency(direction, types)
	nodes := map[string]record{from: a.state.Entities[from]}
	if from != to {
		require(budget.Nodes >= 2, "INVALID_INPUT", "Path node budget must include both selected endpoints")
		nodes[to] = a.state.Entities[to]
	}
	edges := map[string]record{}
	paths := []any{}
	truncated := false
	work := 0
	maxWork := budget.Edges * budget.Paths * 6
	type path struct {
		ids   []string
		links []string
	}
	queue := []path{{[]string{from}, []string{}}}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		work++
		if work > maxWork {
			truncated = true
			break
		}
		last := current.ids[len(current.ids)-1]
		if last == to {
			if len(paths) >= budget.Paths {
				truncated = true
				break
			}
			newNodes, newEdges := 0, 0
			for _, id := range current.ids {
				if nodes[id] == nil {
					newNodes++
				}
			}
			for _, id := range current.links {
				if edges[id] == nil {
					newEdges++
				}
			}
			if len(nodes)+newNodes > budget.Nodes || len(edges)+newEdges > budget.Edges {
				truncated = true
				continue
			}
			for _, id := range current.ids {
				nodes[id] = a.state.Entities[id]
			}
			for _, id := range current.links {
				edges[id] = a.state.Links[id]
			}
			paths = append(paths, record{"node_ids": current.ids, "edge_ids": current.links})
			continue
		}
		if len(current.links) >= depth {
			continue
		}
		for _, e := range adj[last] {
			next := otherEndpoint(e, last)
			if contains(current.ids, next) {
				continue
			}
			if len(queue) >= maxWork {
				truncated = true
				break
			}
			ids := append(append([]string{}, current.ids...), next)
			links := append(append([]string{}, current.links...), idOf(e))
			queue = append(queue, path{ids, links})
		}
	}
	return graphResult(nodes, edges, paths, truncated)
}

func (a *App) topology(in record) Response {
	view := text(in["view"])
	require(contains([]string{"overview", "deployment", "traffic"}, view), "INVALID_INPUT", "Topology view must be overview/deployment/traffic")
	if view == "overview" {
		return a.overview(in)
	}
	allowedInput(in, "view", "root_id", "depth", "limits")
	root := text(in["root_id"])
	r := a.state.Entities[root]
	require(active(r), "NOT_FOUND", "Topology root must be a non-retired recorded entity")
	allowed := []string{"host", "service", "endpoint", "resource"}
	types := []string{"runs_on", "exposes", "bound_to", "uses", "part_of", "located_in"}
	if view == "traffic" {
		allowed = []string{"domain", "route", "endpoint", "service", "host", "resource"}
		types = []string{"routed_by", "handled_by", "forwards_to", "exposes", "bound_to", "runs_on"}
		if text(r["kind"]) == "resource" {
			require(contains([]string{"cloudfront_distribution", "cloudflare_worker", "nat_gateway"}, text(obj(r["attributes"])["resource_type"])), "INVALID_INPUT", "Traffic resource root must be a registered forwarding resource")
		}
	}
	require(contains(allowed, text(r["kind"])), "INVALID_INPUT", "Entity kind is not supported by this topology template")
	depth := limit(in["depth"], 2, 5)
	budget := readBudget(in["limits"], false)
	data := a.walk(root, depth, "both", types, budget)
	data["view"] = view
	data["root_id"] = root
	data["depth"] = depth
	data["direction"] = "both"
	data["meaning"] = "Recorded relationships, not verified live reachability or physical wiring"
	response := a.success(data)
	response.Meta["truncated"] = data["truncated"]
	return response
}

type overviewData struct {
	Selected    map[string]record
	Matched     map[string]bool
	Anchors     []string
	Members     map[string]map[string]bool
	GroupFor    map[string]string
	GroupNames  map[string]string
	Projections map[string]record
}

func (a *App) overviewModel(filters record) overviewData {
	allowedInput(filters, "project", "environment")
	for _, value := range filters {
		_, ok := value.(string)
		require(ok, "INVALID_INPUT", "Overview filters are project/environment strings")
	}
	m := overviewData{Selected: map[string]record{}, Matched: map[string]bool{}, Members: map[string]map[string]bool{}, GroupFor: map[string]string{}, GroupNames: map[string]string{}, Projections: map[string]record{}}
	for id, r := range a.state.Entities {
		if !active(r) {
			continue
		}
		match := true
		for field, value := range filters {
			if value != "" && r[field] != value {
				match = false
			}
		}
		if match {
			m.Selected[id] = r
			m.Matched[id] = true
		}
	}
	// Project filters add only explicitly adjacent host/resource context. They
	// never recursively pull another project's deployed services into the view.
	for _, e := range a.state.Links {
		if !active(e) {
			continue
		}
		from, to := text(e["from_id"]), text(e["to_id"])
		for _, pair := range [][2]string{{from, to}, {to, from}} {
			if !m.Matched[pair[0]] {
				continue
			}
			r := a.state.Entities[pair[1]]
			if active(r) && contains([]string{"host", "resource"}, text(r["kind"])) {
				m.Selected[pair[1]] = r
			}
		}
	}
	for _, id := range sortedKeys(m.Selected) {
		r := m.Selected[id]
		if !contains([]string{"host", "resource"}, text(r["kind"])) {
			continue
		}
		m.Anchors = append(m.Anchors, id)
		group := text(r["project"])
		if group == "" {
			group = "未归属项目"
		}
		if !m.Matched[id] {
			group = "共享上下文"
		}
		key := "view-group:" + hash(group)[:16]
		m.GroupFor[id] = key
		m.GroupNames[key] = group
		if m.Members[key] == nil {
			m.Members[key] = map[string]bool{}
		}
		m.Members[key][id] = true
	}
	// Fold explicit service placement and endpoint binding into their anchor's
	// group. Orphan records receive a view group instead of a fabricated host.
	assigned := map[string]bool{}
	for _, e := range a.state.Links {
		if !active(e) || !contains([]string{"runs_on", "bound_to", "uses", "located_in", "part_of"}, text(e["kind"])) {
			continue
		}
		from, to := text(e["from_id"]), text(e["to_id"])
		if m.Selected[from] == nil || m.Selected[to] == nil {
			continue
		}
		group := m.GroupFor[to]
		if group == "" {
			group = m.GroupFor[from]
		}
		if group != "" {
			m.Members[group][from] = true
			m.Members[group][to] = true
			assigned[from] = true
			assigned[to] = true
		}
	}
	for id, r := range m.Selected {
		if assigned[id] || m.GroupFor[id] != "" {
			continue
		}
		project := text(r["project"])
		if project == "" {
			project = "未归属项目"
		}
		name := project + " · 未关联到主机/资源"
		key := "view-group:" + hash(name)[:16]
		m.GroupNames[key] = name
		if m.Members[key] == nil {
			m.Members[key] = map[string]bool{}
		}
		m.Members[key][id] = true
	}
	placements := map[string][]record{}
	bindings := map[string][]record{}
	uses := map[string][]record{}
	handled := map[string][]record{}
	forward := map[string][]record{}
	for _, id := range sortedKeys(a.state.Links) {
		e := a.state.Links[id]
		if !active(e) {
			continue
		}
		from, to := text(e["from_id"]), text(e["to_id"])
		if m.Selected[from] == nil || m.Selected[to] == nil {
			continue
		}
		switch text(e["kind"]) {
		case "runs_on":
			placements[from] = append(placements[from], e)
		case "bound_to":
			bindings[from] = append(bindings[from], e)
		case "uses":
			uses[from] = append(uses[from], e)
		case "handled_by":
			handled[from] = append(handled[from], e)
		case "forwards_to":
			forward[from] = append(forward[from], e)
		}
	}
	project := func(from, to, label string, nodeIDs, edgeIDs []string) {
		if from == to || m.GroupFor[from] == "" || m.GroupFor[to] == "" {
			return
		}
		key := "view-edge:" + hash([]string{from, to, label})[:24]
		projection := m.Projections[key]
		if projection == nil {
			projection = record{"id": key, "from_id": from, "to_id": to, "label": label, "paths": []any{}}
			m.Projections[key] = projection
		}
		projection["paths"] = append(array(projection["paths"]), record{"node_ids": nodeIDs, "edge_ids": edgeIDs})
	}
	for service, deployments := range placements {
		for _, deployment := range deployments {
			host := text(deployment["to_id"])
			for _, use := range uses[service] {
				resource := text(use["to_id"])
				project(host, resource, "资源使用投影", []string{host, service, resource}, []string{idOf(deployment), idOf(use)})
			}
		}
	}
	for route, handlers := range handled {
		for _, handler := range handlers {
			proxy := text(handler["to_id"])
			proxyPlaces := placements[proxy]
			if m.GroupFor[proxy] != "" {
				proxyPlaces = []record{{"id": "", "to_id": proxy}}
			}
			for _, place := range proxyPlaces {
				source := text(place["to_id"])
				for _, upstream := range forward[route] {
					endpoint := text(upstream["to_id"])
					for _, bound := range bindings[endpoint] {
						target := text(bound["to_id"])
						ids := []string{source, proxy, route, endpoint, target}
						edges := []string{idOf(place), idOf(handler), idOf(upstream), idOf(bound)}
						if idOf(place) == "" {
							ids = []string{source, route, endpoint, target}
							edges = edges[1:]
						}
						project(source, target, "回源链路投影", ids, edges)
					}
				}
			}
		}
	}
	// A reference/cursor must reproduce exactly the same order when recomputed.
	for _, projection := range m.Projections {
		paths := array(projection["paths"])
		sort.Slice(paths, func(i, j int) bool { return js(paths[i]) < js(paths[j]) })
		projection["paths"] = paths
	}
	return m
}

func (a *App) overview(in record) Response {
	if ref := text(in["projection_ref"]); ref != "" {
		allowedInput(in, "view", "projection_ref", "cursor", "limit")
		token := a.readToken(ref, "overview-members", "", "VIEW_STALE")
		filters := obj(token.Selector["filters"])
		m := a.overviewModel(filters)
		selector := text(token.Selector["kind"])
		id := text(token.Selector["id"])
		members := []any{}
		paths := []any{}
		switch selector {
		case "group":
			group := m.Members[id]
			require(group != nil, "INVALID_INPUT", "Unknown overview group reference")
			for _, memberID := range sortedKeys(group) {
				members = append(members, clone(m.Selected[memberID]))
			}
		case "edge":
			projection := m.Projections[id]
			require(projection != nil, "INVALID_INPUT", "Unknown overview aggregate reference")
			paths = array(projection["paths"])
			members = paths
		case "anchor":
			require(m.GroupFor[id] != "", "INVALID_INPUT", "Unknown overview anchor reference")
			members = append(members, clone(m.Selected[id]))
			seen := map[string]bool{id: true}
			for _, edgeID := range sortedKeys(a.state.Links) {
				e := a.state.Links[edgeID]
				if !active(e) || !contains([]string{"runs_on", "bound_to", "uses", "located_in", "part_of"}, text(e["kind"])) {
					continue
				}
				from, to := text(e["from_id"]), text(e["to_id"])
				if from != id && to != id {
					continue
				}
				other := otherEndpoint(e, id)
				if m.Selected[other] != nil && !seen[other] {
					seen[other] = true
					members = append(members, clone(m.Selected[other]))
				}
			}
		default:
			fail("INVALID_INPUT", "Unknown overview projection template")
		}
		fingerprint := hash(record{"reference": ref})
		offset := 0
		if cursor := text(in["cursor"]); cursor != "" {
			offset = a.readToken(cursor, "overview-member-page", fingerprint, "VIEW_STALE").Offset
		}
		size := limit(in["limit"], 20, 100)
		require(offset <= len(members), "INVALID_INPUT", "Member cursor is out of range")
		end := offset + size
		if end > len(members) {
			end = len(members)
		}
		page := members[offset:end]
		nodes, edges := map[string]record{}, map[string]record{}
		pagePaths := []any{}
		truncated := false
		if selector == "edge" {
			end = offset
			for _, value := range page {
				path := obj(value)
				newNodes, newEdges := 0, 0
				for _, nodeID := range stringsOf(path["node_ids"]) {
					if nodes[nodeID] == nil {
						newNodes++
					}
				}
				for _, edgeID := range stringsOf(path["edge_ids"]) {
					if edges[edgeID] == nil {
						newEdges++
					}
				}
				if len(pagePaths) >= 50 || len(nodes)+newNodes > 200 || len(edges)+newEdges > 400 {
					truncated = true
					break
				}
				for _, nodeID := range stringsOf(path["node_ids"]) {
					nodes[nodeID] = a.state.Entities[nodeID]
				}
				for _, edgeID := range stringsOf(path["edge_ids"]) {
					edges[edgeID] = a.state.Links[edgeID]
				}
				pagePaths = append(pagePaths, value)
				end++
			}
			page = members[offset:end]
		} else {
			for _, value := range page {
				r := obj(value)
				nodes[idOf(r)] = r
			}
			for _, edgeID := range sortedKeys(a.state.Links) {
				e := a.state.Links[edgeID]
				if active(e) && nodes[text(e["from_id"])] != nil && nodes[text(e["to_id"])] != nil {
					if len(edges) >= 400 {
						truncated = true
						break
					}
					edges[idOf(e)] = e
				}
			}
		}
		truncated = truncated || end < len(members)
		data := graphResult(nodes, edges, pagePaths, truncated)
		var next any
		if end < len(members) {
			next = a.signToken("overview-member-page", fingerprint, end, nil)
		}
		data["view"] = "overview"
		data["projection_ref"] = ref
		data["items"] = page
		data["member_count"] = len(members)
		data["count_kind"] = "exact"
		data["next_cursor"] = next
		data["has_more"] = next != nil
		response := a.success(data)
		response.Meta["next_cursor"] = next
		response.Meta["truncated"] = truncated
		return response
	}
	allowedInput(in, "view", "filters", "limits", "cursor")
	filters := obj(in["filters"])
	if in["filters"] != nil {
		require(filters != nil, "INVALID_INPUT", "filters must be a project/environment object")
	}
	budget := readBudget(in["limits"], true)
	m := a.overviewModel(filters)
	// Orphan groups consume the same page budget as real anchors. A database
	// containing many unplaced projects must still produce a bounded first view.
	viewItems := append([]string{}, m.Anchors...)
	orphanGroups := map[string]bool{}
	for _, groupID := range sortedKeys(m.Members) {
		hasAnchor := false
		for memberID := range m.Members[groupID] {
			if m.GroupFor[memberID] != "" {
				hasAnchor = true
				break
			}
		}
		if !hasAnchor {
			orphanGroups[groupID] = true
			viewItems = append(viewItems, groupID)
		}
	}
	fingerprint := hash(record{"filters": filters, "template_version": 1})
	offset := 0
	if cursor := text(in["cursor"]); cursor != "" {
		offset = a.readToken(cursor, "overview", fingerprint, "VIEW_STALE").Offset
	}
	require(offset <= len(viewItems), "INVALID_INPUT", "Overview cursor is outside the asset range")
	end := offset + budget.Nodes
	if end > len(viewItems) {
		end = len(viewItems)
	}
	nodes := map[string]record{}
	groups := []any{}
	onPage := map[string]bool{}
	pageAnchors := []string{}
	for _, id := range viewItems[offset:end] {
		if orphanGroups[id] {
			onPage[id] = true
			continue
		}
		pageAnchors = append(pageAnchors, id)
		r := clone(m.Selected[id])
		r["group_id"] = m.GroupFor[id]
		r["context"] = !m.Matched[id]
		r["projection_ref"] = a.signToken("overview-members", fingerprint, 0, record{"kind": "anchor", "id": id, "filters": filters})
		count := 0
		for _, e := range a.state.Links {
			if active(e) && (text(e["from_id"]) == id || text(e["to_id"]) == id) && m.Selected[otherEndpoint(e, id)] != nil {
				count++
			}
		}
		r["member_count"] = count
		r["count_kind"] = "exact"
		nodes[id] = r
		onPage[m.GroupFor[id]] = true
	}
	for _, key := range sortedKeys(m.Members) {
		nodeIDs := []string{}
		for _, id := range pageAnchors {
			if m.GroupFor[id] == key {
				nodeIDs = append(nodeIDs, id)
			}
		}
		if !onPage[key] {
			continue
		}
		matched, contextCount := 0, 0
		for id := range m.Members[key] {
			if m.Matched[id] {
				matched++
			} else {
				contextCount++
			}
		}
		groups = append(groups, record{"id": key, "name": m.GroupNames[key], "node_ids": nodeIDs, "member_count": len(m.Members[key]), "matched_count": matched, "context_count": contextCount, "count_kind": "exact", "projection_ref": a.signToken("overview-members", fingerprint, 0, record{"kind": "group", "id": key, "filters": filters})})
	}
	edges := map[string]record{}
	truncated := end < len(viewItems)
	for _, id := range sortedKeys(a.state.Links) {
		e := a.state.Links[id]
		if active(e) && nodes[text(e["from_id"])] != nil && nodes[text(e["to_id"])] != nil {
			if len(edges) >= budget.Edges {
				truncated = true
				break
			}
			edges[id] = e
		}
	}
	aggregates := []any{}
	for _, id := range sortedKeys(m.Projections) {
		projection := m.Projections[id]
		if nodes[text(projection["from_id"])] == nil || nodes[text(projection["to_id"])] == nil {
			continue
		}
		if len(edges)+len(aggregates) >= budget.Edges {
			truncated = true
			break
		}
		r := pick(projection, []string{"id", "from_id", "to_id", "label"})
		r["member_count"] = len(array(projection["paths"]))
		r["count_kind"] = "exact"
		r["projection_ref"] = a.signToken("overview-members", fingerprint, 0, record{"kind": "edge", "id": id, "filters": filters})
		aggregates = append(aggregates, r)
	}
	data := graphResult(nodes, edges, []any{}, truncated)
	data["view"] = "overview"
	data["groups"] = groups
	data["aggregate_edges"] = aggregates
	data["total_anchors"] = len(m.Anchors)
	data["total_view_items"] = len(viewItems)
	data["count_kind"] = "exact"
	var next any
	if end < len(viewItems) {
		next = a.signToken("overview", fingerprint, end, nil)
	}
	data["next_cursor"] = next
	data["has_more"] = next != nil
	response := a.success(data)
	response.Meta["truncated"] = truncated
	response.Meta["next_cursor"] = next
	return response
}

func (a *App) changes(in record, p Principal) Response {
	allowedInput(in, "request_id", "generation", "entity_id", "relation_id", "since", "until", "limit", "cursor")
	if requestID := text(in["request_id"]); requestID != "" {
		for _, key := range []string{"entity_id", "relation_id", "since", "until", "limit", "cursor"} {
			require(in[key] == nil, "INVALID_INPUT", "Receipt lookup and audit filters are mutually exclusive")
		}
		generation := text(in["generation"])
		if generation == "" {
			generation = text(a.state.Meta["generation"])
		}
		for _, event := range a.state.Changes {
			if text(event["record_type"]) == "receipt" && text(event["request_id"]) == requestID && text(event["principal_id"]) == p.ID && text(event["generation"]) == generation {
				return a.success(pick(clone(event), []string{"id", "request_id", "principal_id", "generation", "committed", "committed_revision", "created_at", "response"}))
			}
		}
		return a.failure("NOT_FOUND", "No receipt found for this principal and generation; absence does not prove a disconnected request was cancelled", record{"request_id": requestID, "generation": generation})
	}
	var since, until time.Time
	for _, key := range []string{"since", "until"} {
		if value := text(in[key]); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			require(err == nil, "INVALID_INPUT", "Audit timestamps must be RFC3339")
			if key == "since" {
				since = parsed
			} else {
				until = parsed
			}
		}
	}
	require(since.IsZero() || until.IsZero() || !since.After(until), "INVALID_INPUT", "since must not be after until")
	fingerprint := hash(record{"principal": p.ID, "generation": in["generation"], "entity_id": in["entity_id"], "relation_id": in["relation_id"], "since": in["since"], "until": in["until"]})
	offset := 0
	if cursor := text(in["cursor"]); cursor != "" {
		offset = a.readToken(cursor, "changes", fingerprint, "CURSOR_STALE").Offset
	}
	size := limit(in["limit"], 20, 200)
	matching := []record{}
	for _, event := range a.state.Changes {
		if generation := text(in["generation"]); generation != "" && generation != text(event["generation"]) {
			continue
		}
		stamp, _ := time.Parse(time.RFC3339Nano, text(event["created_at"]))
		if !since.IsZero() && stamp.Before(since) || !until.IsZero() && stamp.After(until) {
			continue
		}
		if id := text(in["entity_id"]); id != "" && !eventTouches(event, id, "entity") {
			continue
		}
		if id := text(in["relation_id"]); id != "" && !eventTouches(event, id, "relation") {
			continue
		}
		matching = append(matching, pick(event, []string{"id", "record_type", "request_id", "principal_id", "transport", "client_kind", "generation", "committed", "committed_revision", "created_at", "diff"}))
	}
	sort.Slice(matching, func(i, j int) bool {
		if text(matching[i]["created_at"]) != text(matching[j]["created_at"]) {
			return text(matching[i]["created_at"]) > text(matching[j]["created_at"])
		}
		return idOf(matching[i]) < idOf(matching[j])
	})
	require(offset <= len(matching), "INVALID_INPUT", "Cursor is outside audit range")
	end := offset + size
	if end > len(matching) {
		end = len(matching)
	}
	var next any
	if end < len(matching) {
		next = a.signToken("changes", fingerprint, end, nil)
	}
	items := []any{}
	for _, event := range matching[offset:end] {
		items = append(items, clone(event))
	}
	response := a.success(record{"items": items, "next_cursor": next, "has_more": next != nil, "total": len(matching), "count_kind": "exact"})
	response.Meta["next_cursor"] = next
	response.Meta["total"] = len(matching)
	return response
}
func eventTouches(event record, id, kind string) bool {
	for _, value := range array(event["diff"]) {
		d := obj(value)
		if text(d["type"]) == kind && text(d["id"]) == id {
			return true
		}
	}
	return false
}
