// Package migrate builds private, reviewable shadow candidates. Markdown is
// parsed structurally; only explicitly recognised columns become asset fields.
package migrate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"devops.local/cmdb/internal/core"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

type Record = map[string]any
type Source struct {
	ID      string `json:"source_id"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Hash    string `json:"hash"`
}
type Manifest struct {
	Sources []Source `json:"sources"`
	// DocumentIDs preserves existing references when Markdown line numbers move.
	DocumentIDs map[string]string `json:"document_ids,omitempty"`
	// Explicit aliases are reviewed identities, never inferred from a shared IP.
	HostAliases map[string]string `json:"host_aliases,omitempty"`
	Entities    []Record          `json:"entities,omitempty"`
	Relations   []Record          `json:"relations,omitempty"`
	Reviews     []Review          `json:"reviews,omitempty"`
}
type Review struct {
	Key      string `json:"key"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}
type Plan struct {
	SchemaVersion   int      `json:"schema_version"`
	EngineVersion   string   `json:"engine_version"`
	TargetMode      string   `json:"target_mode"`
	Target          string   `json:"target"`
	BaseRevision    int      `json:"base_revision"`
	IdentityVersion int      `json:"identity_version"`
	CreatedAt       string   `json:"created_at"`
	Sources         []Source `json:"sources"`
	Coverage        []Record `json:"coverage"`
	Conflicts       []Record `json:"conflicts"`
	Reviews         []Review `json:"reviews,omitempty"`
	Candidate       Record   `json:"candidate"`
	PlanHash        string   `json:"plan_hash"`
}

func digest(b []byte) string { v := sha256.Sum256(b); return hex.EncodeToString(v[:]) }
func encoded(v any) []byte   { b, _ := json.Marshal(v); return b }
func canonical(path string) (string, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	if real, e := filepath.EvalSymlinks(p); e == nil {
		return real, nil
	}
	parent, e := filepath.EvalSymlinks(filepath.Dir(p))
	if e != nil {
		return "", e
	}
	return filepath.Join(parent, filepath.Base(p)), nil
}
func (s *Source) read() ([]byte, error) {
	p, e := canonical(s.Path)
	if e != nil {
		return nil, e
	}
	s.Path = p
	b, e := os.ReadFile(p)
	if e != nil {
		return nil, errors.New("cannot read migration source")
	}
	h := digest(b)
	if s.Hash != "" && s.Hash != h {
		return nil, errors.New("SOURCE_CHANGED: source hash no longer matches")
	}
	s.Hash = h
	return b, nil
}
func ReadManifest(path string) (Manifest, error) {
	var m Manifest
	b, e := os.ReadFile(path)
	if e != nil {
		return m, e
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e = d.Decode(&m); e != nil {
		return m, errors.New("invalid source manifest")
	}
	for i := range m.Sources {
		if !filepath.IsAbs(m.Sources[i].Path) {
			m.Sources[i].Path = filepath.Join(filepath.Dir(path), m.Sources[i].Path)
		}
	}
	return m, nil
}
func Build(m Manifest, target string) (p Plan, err error) {
	p = Plan{SchemaVersion: 1, EngineVersion: "0.17.0", TargetMode: "new", BaseRevision: 0, IdentityVersion: 1, CreatedAt: time.Now().UTC().Format(time.RFC3339), Sources: []Source{}, Coverage: []Record{}, Conflicts: []Record{}}
	p.Target, err = canonical(target)
	if err != nil {
		return p, err
	}
	if _, e := os.Stat(p.Target); e == nil {
		return p, errors.New("target must be a new path")
	}
	p.Reviews = m.Reviews
	b := builder{plan: &p, aliases: m.HostAliases, entities: map[string]Record{}, relations: map[string]Record{}, hosts: map[string]string{}, registry: Record{}}
	if len(m.Sources) == 0 {
		return p, errors.New("at least one explicit source is required")
	}
	seen := map[string]bool{}
	for i := range m.Sources {
		s := m.Sources[i]
		if s.ID == "" || s.Project == "" || !regexp.MustCompile(`^[a-zA-Z0-9_-]+$`).MatchString(s.ID) {
			return p, errors.New("source_id and project are required")
		}
		data, e := s.read()
		if e != nil {
			return p, e
		}
		if seen[s.Path] || seen[s.ID] {
			return p, errors.New("duplicate source path or ID")
		}
		seen[s.Path] = true
		seen[s.ID] = true
		p.Sources = append(p.Sources, s)
		b.registry[s.ID] = Record{"source_id": s.ID, "path_hash": digest([]byte(s.Path)), "project": s.Project, "state": "shadow", "owner": "source-ledger", "export_target": "", "file_sha256": s.Hash, "authority": "record"}
		if s.Kind == "evidence" {
			// Bind external configuration to the plan without parsing it as a ledger.
			b.plan.Coverage = append(b.plan.Coverage, Record{"source_id": s.ID, "category": "evidence_only"})
			continue
		}
		if s.Kind == "inventory" {
			b.inventory(s, data)
			continue
		}
		if s.Kind != "markdown" {
			return p, errors.New("source kind must be markdown, inventory or evidence")
		}
		b.markdown(s, data)
	}
	b.crossCheckInventory()
	for _, r := range m.Entities {
		b.entities[str(r["id"])] = r
		remaining := []Record{}
		for _, conflict := range p.Conflicts {
			if str(conflict["code"]) == "DUPLICATE_IDENTITY" && str(conflict["entity_id"]) == str(r["id"]) {
				continue
			}
			remaining = append(remaining, conflict)
		}
		p.Conflicts = remaining
	}
	for _, r := range m.Relations {
		b.link(r)
	}
	for id := range m.DocumentIDs {
		if b.entities[id] == nil {
			return p, errors.New("document remapping source missing")
		}
	}
	entities, relations := []Record{}, []Record{}
	for _, id := range keys(b.entities) {
		r := b.entities[id]
		if stable, ok := m.DocumentIDs[id]; ok {
			if str(r["kind"]) != "document" || !strings.HasPrefix(stable, "document:"+str(r["source_id"])+":") {
				return p, errors.New("invalid document remapping")
			}
			r["id"] = stable
		}
		entities = append(entities, r)
	}
	for _, id := range keys(b.relations) {
		r := b.relations[id]
		for _, k := range []string{"from_id", "to_id"} {
			if stable, ok := m.DocumentIDs[str(r[k])]; ok {
				r[k] = stable
			}
		}
		relations = append(relations, r)
	}
	p.Candidate, err = core.BuildCandidateSnapshot(entities, relations, b.registry)
	if err != nil {
		return p, err
	}
	p.PlanHash = digest(encoded(p))
	return p, nil
}
func keys(m map[string]Record) []string {
	k := []string{}
	for id := range m {
		k = append(k, id)
	}
	sort.Strings(k)
	return k
}
func Verify(p Plan, target string) error {
	saved := p.PlanHash
	p.PlanHash = ""
	if len(saved) != 64 || saved != digest(encoded(p)) {
		return errors.New("PLAN_CHANGED: plan content hash is invalid")
	}
	t, e := canonical(target)
	if e != nil {
		return e
	}
	if t != p.Target || p.TargetMode != "new" || p.BaseRevision != 0 || p.SchemaVersion != 1 || p.EngineVersion != "0.17.0" || p.IdentityVersion != 1 {
		return errors.New("PLAN_CHANGED: target or version differs")
	}
	if len(p.Conflicts) > 0 {
		return errors.New("UNRESOLVED_CONFLICTS: resolve the manifest and regenerate the plan")
	}
	for _, source := range p.Sources {
		if _, e := source.read(); e != nil {
			return e
		}
	}
	return nil
}
func ReadPlan(path string) (Plan, error) {
	var p Plan
	b, e := os.ReadFile(path)
	if e != nil {
		return p, e
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	e = d.Decode(&p)
	if e != nil {
		return p, errors.New("invalid migration plan")
	}
	return p, nil
}
func WritePlan(dir string, p Plan) error {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	if e := PrivateJSON(filepath.Join(dir, "plan.json"), p); e != nil {
		return e
	}
	return PrivateJSON(filepath.Join(dir, "coverage.json"), Record{"sources": p.Sources, "coverage": p.Coverage, "conflicts": p.Conflicts, "plan_hash": p.PlanHash})
}
func PrivateJSON(path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	return PrivateWrite(path, append(b, '\n'))
}
func PrivateWrite(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".cmdb-write-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e != nil {
		f.Close()
		return e
	}
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(name, path)
}

type builder struct {
	plan                *Plan
	aliases             map[string]string
	entities, relations map[string]Record
	hosts               map[string]string
	registry            Record
	references          []inventoryReference
}

func str(v any) string { s, _ := v.(string); return s }
func (b *builder) add(r Record) {
	id := str(r["id"])
	if old := b.entities[id]; old != nil {
		if !bytes.Equal(encoded(old), encoded(r)) {
			b.plan.Conflicts = append(b.plan.Conflicts, Record{"code": "DUPLICATE_IDENTITY", "entity_id": id, "resolution": "Use explicit manifest mappings; do not merge shared addresses automatically"})
		}
		return
	}
	b.entities[id] = r
}
func (b *builder) link(r Record) {
	key := digest(encoded([]string{str(r["from_id"]), str(r["kind"]), str(r["to_id"]), str(r["qualifier"])}))
	b.relations[key] = r
}
func evidence(s Source, heading string, start, end int) []any {
	return []any{Record{"source_id": s.ID, "path": s.Path, "heading": heading, "line_start": start, "line_end": end, "file_sha256": s.Hash}}
}
func (b *builder) entity(s Source, id, kind, name string, ev []any) Record {
	return Record{"id": id, "kind": kind, "name": name, "project": s.Project, "source_id": s.ID, "status": "unknown", "verification": "documented", "evidence": ev, "attributes": Record{"verification_scope": "source-ledger; not live validation"}}
}
func (b *builder) edge(s Source, from, kind, to string, ev []any) {
	b.link(Record{"from_id": from, "kind": kind, "to_id": to, "source_id": s.ID, "status": "active", "verification": "documented", "evidence": ev})
}

type section struct {
	title      string
	start, end int
	category   string
	ids        []string
}

var sensitive = regexp.MustCompile(`(?i)(凭据|服务账号|API Token|Webhook|^Bot$|登录账号)`)
var currentStop = regexp.MustCompile("(?m)^- 当前状态（[0-9-]+）：[^。\\n]*执行 `docker compose stop`，[^。\\n]*均 Exited")
var historical = regexp.MustCompile(`历史|遗留|停用|停机|阻断|下一步|交付证据|生产源原地初始化`)
var serviceTitle = regexp.MustCompile(`^(\d{1,3}(?:\.\d{1,3}){3})\s*-\s*(.+)$`)
var ipPattern = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
var domainPattern = regexp.MustCompile(`^(?:\*\.)?(?:[a-zA-Z0-9_-]+\.)+[a-zA-Z]{2,}$`)

func plain(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "`", "")) }
func lineAt(data []byte, n int) int {
	if n < 0 {
		return 1
	}
	return bytes.Count(data[:n], []byte{'\n'}) + 1
}
func offset(n ast.Node) int {
	if n.Type() != ast.TypeInline && n.Lines().Len() > 0 {
		return n.Lines().At(0).Start
	}
	if t, ok := n.(*ast.Text); ok {
		return t.Segment.Start
	}
	for child := n.FirstChild(); child != nil; child = child.NextSibling() {
		if pos := offset(child); pos >= 0 {
			return pos
		}
	}
	return -1
}
func (b *builder) markdown(s Source, data []byte) {
	root := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(data))
	sections := []*section{}
	tables := []ast.Node{}
	ast.Walk(root, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if !enter {
			return ast.WalkContinue, nil
		}
		if _, ok := n.(*ast.Heading); ok {
			title := plain(string(n.Text(data)))
			start := lineAt(data, offset(n))
			if len(sections) > 0 {
				sections[len(sections)-1].end = start - 1
			}
			category := "reference_only"
			if sensitive.MatchString(title) {
				category = "sensitive_omitted"
			} else if historical.MatchString(title) {
				category = "historical_or_status"
			}
			sections = append(sections, &section{title: title, start: start, category: category, ids: []string{}})
		}
		if _, ok := n.(*extast.Table); ok {
			tables = append(tables, n)
		}
		return ast.WalkContinue, nil
	})
	if len(sections) == 0 {
		sections = append(sections, &section{title: "Source document", start: 1, category: "reference_only", ids: []string{}})
	}
	sections[len(sections)-1].end = bytes.Count(data, []byte{'\n'}) + 1
	find := func(line int) *section {
		result := sections[0]
		for _, sec := range sections {
			if sec.start > line {
				break
			}
			result = sec
		}
		return result
	}
	docID := func(sec *section) string { return fmt.Sprintf("document:%s:section:%d", s.ID, sec.start) }
	for _, sec := range sections {
		ev := evidence(s, sec.title, sec.start, sec.end)
		doc := b.entity(s, docID(sec), "document", sec.title, ev)
		doc["attributes"].(Record)["source_status"] = sec.category
		b.add(doc)
	}
	for _, table := range tables {
		sec := find(lineAt(data, offset(table)))
		if sec.category == "sensitive_omitted" {
			continue
		}
		headers := []string{}
		rows := [][]string{}
		rowLines := []int{}
		for row := table.FirstChild(); row != nil; row = row.NextSibling() {
			cells := []string{}
			for c := row.FirstChild(); c != nil; c = c.NextSibling() {
				cells = append(cells, plain(string(c.Text(data))))
			}
			if _, ok := row.(*extast.TableHeader); ok {
				headers = cells
			} else {
				rows = append(rows, cells)
				rowLines = append(rowLines, lineAt(data, offset(row)))
			}
		}
		// A sensitive column makes the whole table reference-only. Filtering cells
		// by the contents of each data row is intentionally insufficient.
		private := false
		for _, h := range headers {
			if regexp.MustCompile(`(?i)(密码|用户|账号|token|DSN|credential|tenant|subscription)`).MatchString(h) {
				private = true
			}
		}
		if private {
			sec.category = "sensitive_omitted"
			continue
		}
		for rowIndex, cells := range rows {
			row := Record{}
			for i, h := range headers {
				if i < len(cells) {
					row[h] = cells[i]
				}
			}
			ev := evidence(s, sec.title, rowLines[rowIndex], rowLines[rowIndex])
			before := len(b.entities)
			if addr := str(row["IP"]); addr != "" {
				if ip, e := netip.ParseAddr(addr); e == nil {
					hostID := b.aliases[addr]
					if hostID == "" {
						hostID = "host:" + s.Project + ":" + strings.ReplaceAll(addr, ".", "-")
					}
					name := str(row["主机名"])
					if name == "" || name == "-" {
						name = addr
					}
					r := b.entity(s, hostID, "host", name, ev)
					r["addresses"] = []string{addr}
					if ip.IsPrivate() {
						r["scope"] = "lan"
					} else {
						r["scope"] = "public"
					}
					if previous := b.entities[hostID]; previous != nil && b.aliases[addr] != "" {
						addresses, _ := previous["addresses"].([]string)
						if len(addresses) == 0 {
							for _, v := range previous["addresses"].([]any) {
								addresses = append(addresses, str(v))
							}
						}
						found := false
						for _, a := range addresses {
							if a == addr {
								found = true
							}
						}
						if !found {
							addresses = append(addresses, addr)
						}
						previous["addresses"] = addresses
						previous["evidence"] = append(previous["evidence"].([]any), ev...)
					} else {
						b.add(r)
					}
					b.hosts[addr] = hostID
					sec.ids = append(sec.ids, hostID)
					b.edge(s, hostID, "documented_by", docID(sec), ev)
				}
			}
			if domain := str(row["域名"]); domainPattern.MatchString(domain) {
				id := "domain:" + s.Project + ":" + domain
				r := b.entity(s, id, "domain", domain, ev)
				attrs := r["attributes"].(Record)
				attrs["dns_type"] = "A"
				attrs["value"] = Record{"local": str(row["本地 A"]), "upstream": str(row["上游 A"]), "aaaa": str(row["AAAA"])}
				b.add(r)
				sec.ids = append(sec.ids, id)
				b.edge(s, id, "documented_by", docID(sec), ev)
				for _, addr := range ipPattern.FindAllString(str(row["本地 A"]), -1) {
					if host := b.hosts[addr]; host != "" {
						b.edge(s, id, "resolves_to", host, ev)
					}
				}
			}
			if s.Project != "devops" && isResourceSection(sec.title) {
				b.resourceRow(s, sec, row, ev, docID(sec))
			}
			if len(b.entities) > before && sec.category == "reference_only" {
				sec.category = "structured"
			}
		}
	}
	sourceLines := bytes.Split(data, []byte{'\n'})
	// A service heading asserts placement, but never proves a live listener.
	// Operational topics with an IP prefix are retained as references instead.
	for _, sec := range sections {
		m := serviceTitle.FindStringSubmatch(sec.title)
		if len(m) == 0 || strings.Contains(sec.title, "地址池") {
			continue
		}
		host := b.hosts[m[1]]
		if host == "" {
			key := "placement:" + s.ID + ":" + sec.title
			if b.review(key, "retain_reference") {
				b.plan.Coverage = append(b.plan.Coverage, Record{"key": key, "category": "reviewed_discrepancy", "decision": "retain_reference", "source_id": s.ID, "line_start": sec.start})
				continue
			}
			b.plan.Conflicts = append(b.plan.Conflicts, Record{"code": "UNKNOWN_PLACEMENT", "key": key, "source_id": s.ID, "line": sec.start, "address": m[1]})
			continue
		}
		name := m[2]
		id := "service:" + s.Project + ":" + digest([]byte(m[1] + ":" + name))[:20]
		ev := evidence(s, sec.title, sec.start, sec.end)
		r := b.entity(s, id, "service", name, ev)
		if strings.Contains(name, "停用") || strings.Contains(name, "停机") {
			r["status"] = "stopped"
		}
		for _, line := range sourceLines[sec.start:sec.end] {
			if currentStop.Match(line) {
				r["status"] = "stopped"
			}
		}
		b.add(r)
		b.edge(s, id, "runs_on", host, ev)
		b.edge(s, id, "documented_by", docID(sec), ev)
		sec.ids = append(sec.ids, id)
		b.published(s, sec, data, id, host, m[1])
		sec.category = "structured"
	}
	b.routes(s, data, sections)
	for _, sec := range sections {
		b.entities[docID(sec)]["attributes"].(Record)["source_status"] = sec.category
	}
	for _, sec := range sections {
		b.plan.Coverage = append(b.plan.Coverage, Record{"source_id": s.ID, "heading": sec.title, "line_start": sec.start, "line_end": sec.end, "category": sec.category, "entity_ids": sec.ids, "reason": "Only recognised asset columns and placement headings imported; other content is a source reference"})
	}
}
func isResourceSection(title string) bool {
	for _, s := range []string{"网络与主机", "数据源与计算存储", "实时数据", "FeatureStore 与推荐引擎", "服务与制品"} {
		if strings.Contains(title, s) {
			return true
		}
	}
	return false
}
func resourceType(label string) string {
	l := strings.ToLower(label)
	for _, pair := range [][2]string{{"vswitch", "subnet"}, {"vpc", "vpc"}, {"ecs", "compute"}, {"nat", "nat_gateway"}, {"rds", "managed_database"}, {"postgres", "managed_database"}, {"redis", "cache"}, {"datahub", "topic"}, {"flink", "data_pipeline"}, {"dataworks", "data_pipeline"}, {"featurestore", "feature_store"}, {"pairec", "model_deployment"}, {"eas", "model_deployment"}, {"maxcompute", "cloud_project"}, {"oss", "bucket"}} {
		if strings.Contains(l, pair[0]) {
			return pair[1]
		}
	}
	return "artifact"
}
func (b *builder) resourceRow(s Source, sec *section, row Record, ev []any, doc string) {
	product, name := str(row["产品"]), str(row["资源"])
	if product == "" {
		product = name
		name = str(row["标识"])
	}
	if product == "" {
		product = str(row["服务"])
		name = product
	}
	if product == "" || name == "" {
		return
	}
	status := str(row["状态"])
	if strings.Contains(status, "MISSING") || strings.Contains(status, "OPTIONAL") {
		return
	}
	// Identifiers/configuration cells remain in the ledger. Mixed prose may
	// contain business extracts; an evidence pointer is sufficient here.
	id := "resource:" + s.Project + ":" + digest([]byte(product + ":" + name))[:20]
	kind := "resource"
	typ := resourceType(product)
	if typ == "compute" {
		kind = "host"
	} else if str(row["服务"]) != "" {
		kind = "service"
	}
	r := b.entity(s, id, kind, product+" · "+name, ev)
	attrs := r["attributes"].(Record)
	if kind == "resource" {
		attrs["resource_type"] = typ
	}
	attrs["source_status"] = status
	attrs["provider"] = "aliyun"
	if strings.Contains(status, "TEMPORARY") {
		attrs["lifecycle_class"] = "temporary"
	}
	if strings.Contains(status, "VERIFIED-DEV") {
		attrs["verification_scope"] = "development only; documented"
	}
	b.add(r)
	b.edge(s, id, "documented_by", doc, ev)
	sec.ids = append(sec.ids, id)
}
