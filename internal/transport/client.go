package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"devops.local/cmdb/internal/core"
)

type RemoteClient struct {
	BaseURL    string
	Token      string
	HTTP       *http.Client
	InstanceID string
	verifyMu   sync.Mutex
	verified   bool
}

func NewRemote(server, token string) (*RemoteClient, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("server must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("non-loopback servers require HTTPS")
		}
	}
	if token == "" {
		return nil, errors.New("provide CMDB_TOKEN_FILE, --token-file or a private credential")
	}
	return &RemoteClient{BaseURL: strings.TrimRight(server, "/"), Token: token, HTTP: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *RemoteClient) Call(ctx context.Context, action string, input map[string]any, _ core.Principal) core.Response {
	// Bind protocol/instance before any mutation. The observed generation is
	// deliberately not copied into an existing caller intention.
	if action != "get_schema" {
		c.verifyMu.Lock()
		if !c.verified {
			verification := c.do(ctx, "get_schema", map[string]any{})
			if !verification.OK {
				c.verifyMu.Unlock()
				return verification
			}
			c.verified = true
		}
		c.verifyMu.Unlock()
	}
	response := c.do(ctx, action, input)
	if action == "get_schema" && response.OK {
		c.verifyMu.Lock()
		c.verified = true
		c.verifyMu.Unlock()
	}
	return response
}

func (c *RemoteClient) do(ctx context.Context, action string, input map[string]any) core.Response {
	method, path, body, err := requestFor(action, input)
	if err != nil {
		return core.Failure("INVALID_INPUT", err.Error(), nil)
	}
	var encoded []byte
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			return core.Failure("INVALID_INPUT", "Input is not JSON serializable", nil)
		}
	}
	if ctx.Err() != nil {
		return core.Failure("CONNECTION_FAILED", "Request cancelled before sending", nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(encoded))
	if err != nil {
		return core.Failure("CONNECTION_FAILED", "Could not construct request", nil)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for key, header := range map[string]string{"expected_generation": "X-CMDB-Generation", "request_id": "Idempotency-Key", "if_db_revision": "X-CMDB-Revision", "if_revision": "If-Match"} {
		if v, ok := input[key]; ok {
			value := fmt.Sprint(v)
			if key == "if_revision" {
				value = strconv.Quote(value)
			}
			req.Header.Set(header, value)
		}
	}
	var wrote atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }}))
	response, err := c.HTTP.Do(req)
	if err != nil {
		var op *net.OpError
		definitelyNotSent := errors.As(err, &op) && op.Op == "dial" && !wrote.Load()
		if IsWrite(action, input) && !definitelyNotSent {
			return unknown(input, "Connection ended before a trustworthy commit result; query the original request_id receipt or replay exactly the same intent")
		}
		return core.Failure("CONNECTION_FAILED", "Cannot reach configured CMDB server; local fallback is disabled", nil)
	}
	defer response.Body.Close()
	d := json.NewDecoder(io.LimitReader(response.Body, 8<<20))
	d.UseNumber()
	var result core.Response
	if err := d.Decode(&result); err != nil || result.SchemaVersion != 1 || result.Meta == nil || (!result.OK && result.Error == nil) {
		if IsWrite(action, input) {
			return unknown(input, "Server returned an unusable response; query the original request_id receipt")
		}
		return core.Failure("PROTOCOL_ERROR", "Server response is incompatible with CMDB protocol version 1", nil)
	}
	if c.InstanceID != "" {
		if observed, _ := result.Meta["instance_id"].(string); observed != c.InstanceID {
			return core.Failure("INSTANCE_MISMATCH", "Configured server is a different database instance", nil)
		}
	}
	return result
}
func unknown(input map[string]any, message string) core.Response {
	r := core.Failure("OUTCOME_UNKNOWN", message, nil)
	r.Meta["committed"] = nil
	r.Meta["request_id"] = input["request_id"]
	return r
}

func requestFor(action string, input map[string]any) (string, string, map[string]any, error) {
	get := func(path string, exclude ...string) (string, string, map[string]any, error) {
		q := url.Values{}
		omit := map[string]bool{}
		for _, key := range exclude {
			omit[key] = true
		}
		for k, v := range input {
			if omit[k] || isMeta(k) {
				continue
			}
			switch k {
			case "filters":
				b, _ := json.Marshal(v)
				var filters []struct {
					Field string `json:"field"`
					Op    string `json:"op"`
					Value any    `json:"value"`
				}
				if json.Unmarshal(b, &filters) != nil {
					return "", "", nil, errors.New("invalid filters")
				}
				for _, f := range filters {
					if f.Op != "eq" {
						return "", "", nil, errors.New("only equality filters are supported")
					}
					q.Add("filter", f.Field+"="+fmt.Sprint(f.Value))
				}
			case "fields", "types":
				b, _ := json.Marshal(v)
				var fields []string
				if json.Unmarshal(b, &fields) != nil {
					return "", "", nil, errors.New("invalid fields")
				}
				q.Set(k, strings.Join(fields, ","))
			default:
				q.Set(k, fmt.Sprint(v))
			}
		}
		if encoded := q.Encode(); encoded != "" {
			path += "?" + encoded
		}
		return "GET", "/api/v1" + path, nil, nil
	}
	post := func(path string) (string, string, map[string]any, error) { return "POST", "/api/v1" + path, input, nil }
	id := url.PathEscape(fmt.Sprint(input["id"]))
	switch action {
	case "get_schema":
		return get("/schema")
	case "status":
		return get("/status")
	case "list_entities":
		return get("/entities")
	case "list_relations":
		return get("/relations")
	case "get_entity":
		return get("/entities/"+id, "id")
	case "get_relation":
		return get("/relations/"+id, "id")
	case "create_entity":
		return post("/entities")
	case "create_relation":
		return post("/relations")
	case "update_entity":
		return "PATCH", "/api/v1/entities/" + id, input, nil
	case "update_relation":
		if _, ok := input["replacement"]; ok {
			return post("/relations/" + id + "/replacement")
		}
		return "PATCH", "/api/v1/relations/" + id, input, nil
	case "delete_entity":
		return "DELETE", "/api/v1/entities/" + id, nil, nil
	case "delete_relation":
		return "DELETE", "/api/v1/relations/" + id, nil, nil
	case "search_entities":
		return post("/search/entities")
	case "get_graph":
		if input["mode"] == "path" {
			return post("/graph/paths")
		}
		return post("/graph/neighbors")
	case "preview_changes":
		return post("/changes/preview")
	case "apply_changes":
		return post("/changes/apply")
	case "get_changes":
		if request, ok := input["request_id"].(string); ok && request != "" {
			return get("/receipts/"+url.PathEscape(request), "request_id")
		}
		return get("/changes")
	case "inspect_service":
		return get("/views/services/"+url.PathEscape(fmt.Sprint(input["service_id"])), "service_id")
	case "inspect_host":
		return post("/views/hosts/inspect")
	case "get_topology":
		return post("/views/topology")
	case "register_host":
		return post("/workflows/host-register")
	case "move_service":
		return post("/workflows/service-move")
	default:
		return "", "", nil, errors.New("action is unavailable through HTTP; use an explicit local maintenance command")
	}
}
