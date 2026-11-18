package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDotEnvPath(t *testing.T) {
	if got := dotEnvPath("/opt/bin/dbenv"); got != "/opt/bin/.env" {
		t.Fatalf("got %q", got)
	}
}

func TestMergeEnvironment(t *testing.T) {
	inherited := []string{"A=one", "B=two", "PATH=/bin"}
	got := mergeEnvironment(inherited, map[string]string{
		"A": "override",
		"C": "new",
	})
	want := []string{"A=override", "B=two", "PATH=/bin", "C=new"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestMergeEnvironmentDuplicateInherited(t *testing.T) {
	got := mergeEnvironment([]string{"A=one", "A=two"}, nil)
	want := []string{"A=two"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestPrepareExec(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(binDir, "mytool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("PATH=\""+binDir+"\"\nFOO=from-dotenv\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	path, argv, environ, err := prepareExec(envPath, []string{"mytool", "arg1"}, []string{"PATH=/nonexistent", "FOO=inherited"})
	if err != nil {
		t.Fatalf("prepareExec: %v", err)
	}
	if path != tool {
		t.Fatalf("path = %q, want %q", path, tool)
	}
	if !reflect.DeepEqual(argv, []string{"mytool", "arg1"}) {
		t.Fatalf("argv = %#v", argv)
	}
	values := environmentMap(environ)
	if values["FOO"] != "from-dotenv" {
		t.Fatalf("FOO = %q", values["FOO"])
	}
	if values["PATH"] != binDir {
		t.Fatalf("PATH = %q", values["PATH"])
	}
}

func TestPrepareExecErrors(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, ".env")
	if _, _, _, err := prepareExec(missing, []string{"x"}, nil); err == nil {
		t.Fatal("prepareExec succeeded with missing .env")
	}

	invalid := filepath.Join(dir, "invalid.env")
	if err := os.WriteFile(invalid, []byte("NOT VALID"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prepareExec(invalid, []string{"x"}, nil); err == nil {
		t.Fatal("prepareExec succeeded with invalid .env")
	}

	valid := filepath.Join(dir, "valid.env")
	if err := os.WriteFile(valid, []byte("PATH=/nonexistent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prepareExec(valid, []string{"missing-tool"}, nil); err == nil {
		t.Fatal("prepareExec succeeded with missing executable")
	}
}

func TestLookPath(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(dir, "text")
	if err := os.WriteFile(notExecutable, []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := lookPath("tool", map[string]string{"PATH": dir})
	if err != nil || got != executable {
		t.Fatalf("lookPath = %q, %v", got, err)
	}
	if _, err := lookPath("text", map[string]string{"PATH": dir}); err == nil {
		t.Fatal("lookPath found a non-executable file")
	}
	if got, err := lookPath(executable, nil); err != nil || got != executable {
		t.Fatalf("lookPath with slash = %q, %v", got, err)
	}
	if _, err := lookPath("missing", map[string]string{"PATH": dir}); err == nil {
		t.Fatal("lookPath found a missing file")
	}
	if _, err := lookPath("tool", map[string]string{"PATH": ""}); err == nil {
		t.Fatal("lookPath ignored an overridden empty PATH")
	}
}

func TestRunPatchDotEnv(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.env")
	destination := filepath.Join(dir, "destination.env")
	if err := os.WriteFile(source, []byte("B=two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runPatchDotEnv([]string{destination, "--from", source}); err != nil {
		t.Fatalf("runPatchDotEnv: %v", err)
	}
	data, _ := os.ReadFile(destination)
	if string(data) != "B=two\n" {
		t.Fatalf("got %q", data)
	}

	if err := os.WriteFile(destination, []byte("A=one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("C=three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runPatchDotEnv([]string{"--from=" + source, destination}); err != nil {
		t.Fatalf("runPatchDotEnv flags first: %v", err)
	}
	data, _ = os.ReadFile(destination)
	if string(data) != "A=one\nC=three\n" {
		t.Fatalf("got %q", data)
	}
}

func TestRunPatchDotEnvErrors(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.env")
	destination := filepath.Join(dir, "destination.env")
	if err := os.WriteFile(source, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := [][]string{
		{},
		{source, destination},
		{"--from"},
		{"--from", source},
		{"--from", source, "--from", source, destination},
		{"--from", filepath.Join(dir, "missing"), destination},
		{"--from=", destination},
		{"--unknown", destination},
		{"--from", source, source},
	}
	for _, args := range tests {
		if err := runPatchDotEnv(args); err == nil {
			t.Errorf("runPatchDotEnv(%q) succeeded, want error", args)
		}
	}
}

func TestRunUnknownCommand(t *testing.T) {
	if err := run(nil); err == nil {
		t.Fatal("run(nil) succeeded, want error")
	}
	if err := run([]string{"nope"}); err == nil {
		t.Fatal("run(nope) succeeded, want error")
	}
	if err := run([]string{"exec"}); err == nil {
		t.Fatal("run(exec) with no args succeeded, want error")
	}
}

func TestUsageMentionsCommands(t *testing.T) {
	for _, command := range []string{"patch-dotenv", "exec"} {
		if !strings.Contains(usage, command) {
			t.Errorf("usage does not mention %q", command)
		}
	}
}
