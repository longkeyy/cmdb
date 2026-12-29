package core

import (
	"context"
	"time"
)

// Principal is assigned by the transport, never by mutation JSON.
type Principal struct {
	ID string `json:"id"`
	Role string `json:"role"`
	Transport string `json:"transport"`
	ClientKind string `json:"client_kind,omitempty"`
}

type Problem struct {
	Code string `json:"code"`
	Message string `json:"message"`
	Details any `json:"details,omitempty"`
	Stage string `json:"stage,omitempty"`
}

type Response struct {
	SchemaVersion int `json:"schema_version"`
	OK bool `json:"ok"`
	Data any `json:"data,omitempty"`
	Meta map[string]any `json:"meta"`
	Warnings []string `json:"warnings,omitempty"`
	Error *Problem `json:"error,omitempty"`
}

type Caller interface {
	Call(context.Context, string, map[string]any, Principal) Response
}

type Options struct {
	Path string
	Create bool
	ReadOnly bool
	BufferPoolBytes uint64
	LockTimeout time.Duration
}

func Failure(code, message string, details any) Response {
	return Response{SchemaVersion: 1, OK: false, Meta: map[string]any{"committed": false}, Error: &Problem{Code: code, Message: message, Details: details}}
}

// Application actions use MCP names without the cmdb_ prefix. Additional local
// maintenance actions are status, doctor, export_snapshot, import_snapshot,
// reindex, and migration_apply. They must never be exposed by HTTP or MCP.
// Open(Options) returns *App; App implements Caller and Close() error.
