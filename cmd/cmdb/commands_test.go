package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlagsAnywherePreserveObservedIntentAndPatchThreeStates(t *testing.T) {
	o, err := parse([]string{"--format", "json", "entity", "update", "service:test", "--if-revision", "7", "--file", "-", "--if-generation", "observed", "--request-id", "original", "--format=json"})
	if err != nil {
		t.Fatal(err)
	}
	action, input, err := buildCommand(o, strings.NewReader(`{"patch":{"description":null,"port":0,"attributes":{"enabled":false},"tags":[]}}`))
	if err != nil || action != "update_entity" {
		t.Fatalf("command: %s %+v %v", action, input, err)
	}
	if input["expected_generation"] != "observed" || input["request_id"] != "original" || input["if_revision"] != json.Number("7") {
		t.Fatalf("lost intent: %+v", input)
	}
	patch := input["patch"].(map[string]any)
	if patch["description"] != nil || patch["port"] != json.Number("0") || patch["attributes"].(map[string]any)["enabled"] != false || len(patch["tags"].([]any)) != 0 {
		t.Fatalf("lost three-state patch: %+v", patch)
	}
	if _, err := parse([]string{"--format", "json", "entity", "get", "x", "--format", "mermaid"}); err == nil {
		t.Fatal("conflicting global/leaf format accepted")
	}
}
func TestCLIRejectsFileFlagVersionConflicts(t *testing.T) {
	o, err := parse([]string{"apply", "--file", "-", "--if-generation", "newer"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = buildCommand(o, strings.NewReader(`{"expected_generation":"old","operations":[]}`))
	if err == nil {
		t.Fatal("silently refreshed old intent generation")
	}
	var out, diagnostics bytes.Buffer
	code := run([]string{"--server", "http://127.0.0.1:1", "--db", "unrelated.lbdb", "entity", "get", "host:test"}, strings.NewReader(""), &out, &diagnostics)
	if code != 2 || !strings.Contains(out.String(), "client mode does not accept --db") {
		t.Fatalf("mode ambiguity not rejected: %d %s", code, out.String())
	}
}
func TestMCPStartupFailureDoesNotPolluteStdout(t *testing.T) {
	t.Setenv("CMDB_SERVER", "")
	t.Setenv("CMDB_TOKEN", "")
	t.Setenv("CMDB_TOKEN_FILE", "")
	var out, diagnostics bytes.Buffer
	code := run([]string{"mcp"}, strings.NewReader(""), &out, &diagnostics)
	if code == 0 || out.Len() != 0 || diagnostics.Len() == 0 {
		t.Fatalf("MCP stdout polluted: code %d stdout %q stderr %q", code, out.String(), diagnostics.String())
	}
}
func TestOutputExclusiveThenExplicitAtomicReplace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	if err := writeOutput(path, []byte("first"), false); err != nil {
		t.Fatal(err)
	}
	if err := writeOutput(path, []byte("second"), false); err == nil {
		t.Fatal("overwrote output implicitly")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "first" {
		t.Fatal("existing output changed")
	}
	if err := writeOutput(path, []byte("second"), true); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if string(b) != "second" {
		t.Fatal("explicit overwrite not saved")
	}
}

func TestReadOnlyBlocksAdministrativeWritesBeforeOpeningFiles(t *testing.T) {
	for _, command := range []string{"init", "auth init", "auth rotate --role editor", "migrate apply", "restore", "reindex"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			db := filepath.Join(dir, "test.lbdb")
			args := append(strings.Fields(command), "--standalone", "--read-only", "--db", db, "--target", db, "--auth-dir", filepath.Join(dir, "auth"))
			var out, diagnostics bytes.Buffer
			code := run(args, strings.NewReader(""), &out, &diagnostics)
			if code != 8 || !strings.Contains(out.String(), "FORBIDDEN") {
				t.Fatalf("expected read-only rejection, got %d %s", code, out.String())
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("unexpected side effects: %v, %v", files, err)
			}
		})
	}
}

func TestReadOnlyAllowsPlanAndExportValidation(t *testing.T) {
	for _, command := range []string{"migrate plan", "export"} {
		t.Run(command, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "absent.lbdb")
			args := append([]string{"--read-only", "--standalone", "--db", db}, strings.Fields(command)...)
			var out, diagnostics bytes.Buffer
			code := run(args, strings.NewReader(""), &out, &diagnostics)
			if code != 6 || !strings.Contains(out.String(), "MAINTENANCE_FAILED") {
				t.Fatalf("expected maintenance validation, got %d %s", code, out.String())
			}
		})
	}
}
