package render

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestParseTemplatesValidatesAndSorts(t *testing.T) {
	templates, err := ParseTemplates([]string{"B={{Host}}", "A={{Port}}"})
	if err != nil {
		t.Fatalf("ParseTemplates: %v", err)
	}
	if len(templates) != 2 || templates[0].Name != "A" || templates[1].Name != "B" {
		t.Fatalf("unexpected order: %#v", templates)
	}
}

func TestParseTemplatesRejectsInvalid(t *testing.T) {
	tests := [][]string{
		{"NO_EQUALS"},
		{"=value"},
		{"1BAD=value"},
		{"BAD-NAME=value"},
		{"A=one", "A=two"},
	}
	for _, specs := range tests {
		if _, err := ParseTemplates(specs); err == nil {
			t.Errorf("ParseTemplates(%q) succeeded, want error", specs)
		}
	}
}

func TestFromEnv(t *testing.T) {
	templates, err := FromEnv([]string{
		"PATH=/bin",
		"ENV_TEMPLATE_Z=z",
		"ENV_TEMPLATE_A=a",
	}, "ENV_TEMPLATE_")
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if len(templates) != 2 || templates[0].Name != "A" || templates[1].Name != "Z" {
		t.Fatalf("unexpected templates: %#v", templates)
	}
}

func TestAnalyzeRequirements(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   Requirement
	}{
		{"user name", "{{UserName}}", Requirement{ReadWrite: true}},
		{"password", "x{{Password}}", Requirement{ReadWrite: true}},
		{"ro user", "{{RoUser}}", Requirement{ReadOnly: true}},
		{"ro password", "{{RoPassword}}", Requirement{ReadOnly: true}},
		{"both", "{{UserName}} {{RoUser}}", Requirement{ReadWrite: true, ReadOnly: true}},
		{"neutral", "{{Host}}:{{Port}}/{{Database}}", Requirement{}},
		{"literals", "plain", Requirement{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Analyze([]Template{{Name: "X", Source: test.source}})
			if err != nil {
				t.Fatalf("Analyze: %v", err)
			}
			if got != test.want {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestAnalyzeRejectsUnknownSyntax(t *testing.T) {
	tests := []string{
		"{{Nope}}",
		"{{.UserName}}",
		"{{$x}}",
		`{{printf "%s" "x"}}`,
		"{{UserName | printf}}",
		"{{template \"x\"}}",
		"{{UserName",
	}
	for _, source := range tests {
		if _, err := Analyze([]Template{{Name: "X", Source: source}}); err == nil {
			t.Errorf("Analyze(%q) succeeded, want error", source)
		}
	}
}

func TestRender(t *testing.T) {
	values := Values{
		UserName:   "app",
		Password:   "secret",
		RoUser:     "app-ro",
		RoPassword: "rosecret",
		Host:       "db.internal",
		Port:       5433,
		Database:   "mydb",
	}
	assignments, err := Render([]Template{
		{Name: "B", Source: "{{RoUser}}:{{RoPassword}}"},
		{Name: "A", Source: "postgres://{{UserName}}:{{Password}}@{{Host}}:{{Port}}/{{Database}}"},
	}, values)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := []Assignment{
		{Name: "A", Value: "postgres://app:secret@db.internal:5433/mydb"},
		{Name: "B", Value: "app-ro:rosecret"},
	}
	if !reflect.DeepEqual(assignments, want) {
		t.Fatalf("got %#v, want %#v", assignments, want)
	}
}

func TestRenderRejectsUnknown(t *testing.T) {
	if _, err := Render([]Template{{Name: "X", Source: "{{Nope}}"}}, Values{}); err == nil {
		t.Fatal("Render accepted unknown variable")
	}
}

func TestDBURL(t *testing.T) {
	got := DBURL(Values{
		UserName: "user name",
		Password: "p@ss/word",
		Host:     "127.0.0.1",
		Port:     5432,
		Database: "db/name",
	})
	want := "postgres://user%20name:p%40ss%2Fword@127.0.0.1:5432/db%2Fname"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDBURLDefaults(t *testing.T) {
	got := DBURL(Values{UserName: "u", Password: "p", Database: "d"})
	want := "postgres://u:p@localhost:5432/d"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWriteBundle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "outputs")
	files := []File{
		{Name: ".env", Data: []byte("A=1\n"), Mode: 0o444},
		{Name: "env", Data: []byte("export A='1'\n"), Mode: 0o444},
		{Name: "dbenv", Data: []byte("binary"), Mode: 0o555},
	}
	if err := WriteBundle(dir, files); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	for _, file := range files {
		path := filepath.Join(dir, file.Name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", file.Name, err)
		}
		if string(data) != string(file.Data) {
			t.Errorf("%s: got %q, want %q", file.Name, data, file.Data)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != file.Mode {
			t.Errorf("%s: mode %o, want %o", file.Name, info.Mode().Perm(), file.Mode)
		}
	}
}

func TestWriteBundleOverwritesReadOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("OLD=1\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := WriteBundle(dir, []File{{Name: ".env", Data: []byte("NEW=1\n"), Mode: 0o444}}); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if !strings.Contains(string(data), "NEW=1") {
		t.Fatalf("not overwritten: %q", data)
	}
}

func TestWriteBundleRejectsInvalidName(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"", ".", "..", "../escape", "a/b"} {
		if err := WriteBundle(dir, []File{{Name: name, Data: []byte("x"), Mode: 0o444}}); err == nil {
			t.Errorf("WriteBundle accepted %q", name)
		}
	}
}

func TestIsUnsupportedDirSync(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"einval", syscall.EINVAL, true},
		{"enotsup", syscall.ENOTSUP, true},
		{"wrapped einval", &os.PathError{Op: "fsync", Path: "/outputs", Err: syscall.EINVAL}, true},
		{"wrapped enotsup", fmt.Errorf("sync directory: %w", syscall.ENOTSUP), true},
		{"eio", syscall.EIO, false},
		{"other", errors.New("boom"), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isUnsupportedDirSync(test.err); got != test.want {
				t.Fatalf("isUnsupportedDirSync(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}
