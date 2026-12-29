package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

type record = map[string]any
type state struct {
	Entities map[string]record
	Links    map[string]record
	Meta     record
	Changes  []record
}
type fault struct {
	code, message string
	details       any
}

func fail(code, message string, details ...any) {
	var d any
	if len(details) > 0 {
		d = details[0]
	}
	panic(fault{code, message, d})
}
func require(ok bool, code, message string, details ...any) {
	if !ok {
		fail(code, message, details...)
	}
}
func text(v any) string { s, _ := v.(string); return s }
func num(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
func flag(v any) bool  { b, _ := v.(bool); return b }
func obj(v any) record { r, _ := v.(map[string]any); return r }
func array(v any) []any {
	if v == nil {
		return []any{}
	}
	switch a := v.(type) {
	case []any:
		return a
	case []string:
		r := make([]any, len(a))
		for i, s := range a {
			r[i] = s
		}
		return r
	}
	return nil
}
func stringsOf(v any) []string {
	a := array(v)
	r := []string{}
	for _, x := range a {
		r = append(r, text(x))
	}
	return r
}
func contains(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}
func js(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		fail("INVALID_INPUT", "Input cannot be encoded as JSON")
	}
	return string(b)
}
func clone[T any](v T) T { b, _ := json.Marshal(v); var out T; _ = json.Unmarshal(b, &out); return out }
func hash(v any) string  { h := sha256.Sum256([]byte(js(v))); return hex.EncodeToString(h[:]) }
func randomID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func sortedKeys[T any](m map[string]T) []string {
	r := make([]string, 0, len(m))
	for k := range m {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}
func idOf(r record) string { return text(r["id"]) }
func active(r record) bool { return r != nil && text(r["status"]) != "deprecated" }
func relationID(r record) string {
	return "link:" + hash([]string{text(r["from_id"]), text(r["kind"]), text(r["to_id"]), text(r["qualifier"])})[:32]
}
func pick(r record, keys []string) record {
	out := record{}
	for _, k := range keys {
		if v, ok := r[k]; ok {
			out[k] = v
		}
	}
	return out
}

var kinds = []string{"host", "service", "endpoint", "domain", "route", "resource", "account", "document"}
var entityFields = []string{"id", "kind", "name", "aliases", "tags", "project", "environment", "owner", "scope", "status", "runtime_state", "verification", "addresses", "port", "protocol", "uri", "attributes", "evidence", "last_verified_at"}
var linkFields = []string{"id", "from_id", "to_id", "kind", "qualifier", "status", "attributes", "evidence", "verification", "last_verified_at"}
var immutable = []string{"id", "revision", "created_at", "updated_at", "search_text", "source_id"}
var resourceTypes = []string{"vpc", "subnet", "region", "security_group", "nat_gateway", "cloudfront_distribution", "cloudflare_worker", "cloud_project", "data_pipeline", "topic", "table", "model_deployment", "managed_database", "database", "cache", "volume", "storage", "backup", "model", "bucket", "queue", "feature_store", "compute", "artifact"}
var attributeFields = []string{"description", "notes", "resource_type", "provider", "account", "region", "provider_id", "readiness", "verification_scope", "lifecycle_class", "purpose", "transport", "secret_ref", "image", "version", "path", "mounts", "port_mappings", "deployment_path", "source_repository", "backup_scope", "expires_at", "role", "optional", "recorded_at", "source_status", "dns_type", "record_type", "value", "proxied", "address", "target", "upstream", "listener", "runtime", "url", "size", "capacity", "os", "arch", "serial", "model", "labels", "protocol", "container_port", "service_role", "access_path", "summary"}
var secretKey = regexp.MustCompile(`(?i)(password|passwd|private.?key|access.?token|api.?key|credential|webhook|connection.?string|(^|_)dsn($|_)|(^|_)secret($|_)|(^|_)token($|_))`)
var unsafeValue = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY|://[^/\s:@]+:[^/\s@]+@|[?&](token|access_token|api_key|signature|password|secret)=)`)

func guardSecrets(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, value := range x {
			require(!secretKey.MatchString(k) || strings.HasSuffix(k, "_ref"), "SENSITIVE_INPUT", "Secret-bearing fields are not accepted; use an external reference", record{"field": k})
			guardSecrets(value)
		}
	case []any:
		for _, y := range x {
			guardSecrets(y)
		}
	case string:
		require(!unsafeValue.MatchString(x), "SENSITIVE_INPUT", "Credential-bearing content is not accepted")
	}
}
func validateRecord(r record, link bool) {
	allowed := entityFields
	if link {
		allowed = linkFields
	}
	allowed = append(append([]string{}, allowed...), "revision", "created_at", "updated_at", "source_id")
	for k := range r {
		require(contains(allowed, k), "INVALID_INPUT", "Unknown record field", record{"field": k})
	}
	require(len(idOf(r)) > 0 && len(idOf(r)) <= 256 && !strings.ContainsAny(idOf(r), "\n\r\x00/"), "INVALID_INPUT", "id must be a stable identifier without slash or control characters")
	for _, k := range []string{"id", "kind", "name", "project", "environment", "owner", "scope", "status", "runtime_state", "verification", "protocol", "uri", "last_verified_at", "from_id", "to_id", "qualifier"} {
		if v := r[k]; v != nil {
			_, ok := v.(string)
			require(ok, "INVALID_INPUT", k+" must be a string or null")
		}
	}
	if !link {
		require(contains(kinds, text(r["kind"])), "INVALID_INPUT", "Unknown entity kind")
		require(strings.TrimSpace(text(r["name"])) != "", "INVALID_INPUT", "name is required")
	}
	statuses := []string{"active", "stopped", "unknown", "deprecated"}
	if link {
		statuses = []string{"active", "deprecated"}
	}
	require(contains(statuses, text(r["status"])), "INVALID_INPUT", "Invalid lifecycle status")
	require(contains([]string{"documented", "verified", "unverified", "conflicted"}, text(r["verification"])), "INVALID_INPUT", "Invalid verification state")
	if v := r["last_verified_at"]; v != nil && text(v) != "" {
		_, e := time.Parse(time.RFC3339, text(v))
		require(e == nil, "INVALID_INPUT", "last_verified_at must be RFC3339")
	}
	for _, key := range []string{"aliases", "tags", "addresses"} {
		if v, ok := r[key]; ok && v != nil {
			require(array(v) != nil, "INVALID_INPUT", key+" must be an array")
			for _, s := range array(v) {
				_, valid := s.(string)
				require(valid, "INVALID_INPUT", key+" must contain strings")
			}
		}
	}
	if r["port"] != nil {
		n := num(r["port"])
		require(js(r["port"]) == fmt.Sprint(n), "INVALID_INPUT", "port must be an integer")
		require(n >= 1 && n <= 65535, "INVALID_INPUT", "port must be between 1 and 65535")
		r["port"] = n
	}
	if text(r["kind"]) == "host" || text(r["kind"]) == "endpoint" {
		for _, addr := range stringsOf(r["addresses"]) {
			a, e := netip.ParseAddr(addr)
			require(e == nil, "INVALID_INPUT", "addresses must contain IP addresses")
			require(!a.IsUnspecified(), "INVALID_INPUT", "Use a concrete address and explicit scope")
		}
	}
	if r["attributes"] == nil {
		r["attributes"] = record{}
	}
	attributes := obj(r["attributes"])
	require(attributes != nil, "INVALID_INPUT", "attributes must be an object")
	for k := range attributes {
		require(contains(attributeFields, k), "INVALID_INPUT", "Attribute is not registered", record{"field": k})
	}
	if t := text(attributes["resource_type"]); t != "" {
		require(contains(resourceTypes, t), "INVALID_INPUT", "Unknown resource_type")
	}
	if r["evidence"] == nil {
		r["evidence"] = []any{}
	}
	ev := array(r["evidence"])
	require(ev != nil && len(ev) <= 100, "INVALID_INPUT", "evidence must be a bounded array of references")
	for _, entry := range ev {
		m := obj(entry)
		require(m != nil, "INVALID_INPUT", "Evidence must be a structured reference")
		for k := range m {
			require(contains([]string{"path", "heading", "line_start", "line_end", "file_sha256", "field", "recorded_at", "verification_scope", "source_id", "uri"}, k), "INVALID_INPUT", "Evidence stores references, not raw content", record{"field": k})
		}
	}
	if text(r["verification"]) == "verified" {
		require(len(ev) > 0 && text(r["last_verified_at"]) != "", "INVALID_INPUT", "Verified records require evidence and a verification date")
	}
	guardSecrets(pick(r, append(append([]string{}, entityFields...), "from_id", "to_id", "qualifier")))
}
func defaults(r record, link bool) {
	if r["status"] == nil {
		r["status"] = "unknown"
		if link {
			r["status"] = "active"
		}
	}
	if r["verification"] == nil {
		r["verification"] = "unverified"
	}
	if !link {
		if r["runtime_state"] == nil {
			r["runtime_state"] = "unknown"
		}
		for _, k := range []string{"aliases", "tags", "addresses"} {
			if r[k] == nil {
				r[k] = []any{}
			}
		}
	}
}
func tokenize(s string) string {
	r := []string{}
	var word []rune
	flush := func() {
		if len(word) > 0 {
			r = append(r, string(word))
			word = nil
		}
	}
	var previous rune
	for _, c := range strings.ToLower(s) {
		if unicode.Is(unicode.Han, c) {
			flush()
			r = append(r, string(c))
			if previous != 0 {
				r = append(r, string([]rune{previous, c}))
			}
			previous = c
		} else {
			previous = 0
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				word = append(word, c)
			} else {
				flush()
			}
		}
	}
	flush()
	return strings.Join(r, " ")
}
func searchText(r record) string {
	parts := []string{text(r["name"]), idOf(r), text(r["uri"])}
	parts = append(parts, stringsOf(r["aliases"])...)
	parts = append(parts, stringsOf(r["tags"])...)
	parts = append(parts, stringsOf(r["addresses"])...)
	if a := obj(r["attributes"]); a != nil {
		parts = append(parts, text(a["description"]), text(a["notes"]))
	}
	return tokenize(strings.Join(parts, " "))
}
func limit(v any, def, max int) int {
	if v == nil {
		return def
	}
	n := num(v)
	require(n >= 1 && n <= int64(max), "INVALID_INPUT", fmt.Sprintf("limit must be between 1 and %d", max))
	return int(n)
}
