package render

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

func TestPrepareRequirements(t *testing.T) {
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
			prepared, err := Prepare([]Template{{Name: "X", Source: test.source}})
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := prepared.Requirement(); got != test.want {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestPrepareRejectsInvalidTemplates(t *testing.T) {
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
		prepared, err := Prepare([]Template{{Name: "X", Source: source}})
		if err == nil {
			t.Errorf("Prepare(%q) succeeded, want error", source)
		}
		if prepared != nil {
			t.Errorf("Prepare(%q) returned a renderable result after failure", source)
		}
	}
}

func TestPrepareRejectsDuplicateNames(t *testing.T) {
	prepared, err := Prepare([]Template{
		{Name: "X", Source: "one"},
		{Name: "X", Source: "two"},
	})
	if err == nil {
		t.Fatal("Prepare succeeded, want duplicate name error")
	}
	if !strings.Contains(err.Error(), "duplicate template name") {
		t.Fatalf("error = %q, want duplicate template name", err)
	}
	if prepared != nil {
		t.Fatal("Prepare returned a renderable result after failure")
	}
}

func TestPreparedRender(t *testing.T) {
	values := Values{
		UserName:   "app",
		Password:   "secret",
		RoUser:     "app-ro",
		RoPassword: "rosecret",
		Host:       "db.internal",
		Port:       5433,
		Database:   "mydb",
	}
	prepared, err := Prepare([]Template{
		{Name: "B", Source: "{{RoUser}}:{{RoPassword}}"},
		{Name: "A", Source: "postgres://{{UserName}}:{{Password}}@{{Host}}:{{Port}}/{{Database}}"},
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	assignments, err := prepared.Render(values)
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

func TestPreparedRenderRebindsValues(t *testing.T) {
	prepared, err := Prepare([]Template{{Name: "X", Source: "{{UserName}}/{{Password}}"}})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, test := range []struct {
		values Values
		want   string
	}{
		{Values{UserName: "first", Password: "one"}, "first/one"},
		{Values{UserName: "second", Password: "two"}, "second/two"},
	} {
		assignments, err := prepared.Render(test.values)
		if err != nil {
			t.Fatalf("Render: %v", err)
		}
		if len(assignments) != 1 || assignments[0].Value != test.want {
			t.Fatalf("got %#v, want %q", assignments, test.want)
		}
	}
}

func TestPreparedRenderConcurrent(t *testing.T) {
	prepared, err := Prepare([]Template{{Name: "X", Source: "{{UserName}}/{{Password}}"}})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			user := fmt.Sprintf("user%d", i)
			assignments, err := prepared.Render(Values{UserName: user, Password: "secret"})
			if err != nil {
				t.Errorf("Render: %v", err)
				return
			}
			want := user + "/secret"
			if len(assignments) != 1 || assignments[0].Value != want {
				t.Errorf("got %#v, want %q", assignments, want)
			}
		}(i)
	}
	wg.Wait()
}

func TestZeroPreparedCannotRender(t *testing.T) {
	var zero Prepared
	if _, err := zero.Render(Values{}); err == nil {
		t.Fatal("zero Prepared rendered, want error")
	}
	var nilPrepared *Prepared
	if _, err := nilPrepared.Render(Values{}); err == nil {
		t.Fatal("nil Prepared rendered, want error")
	}
}

func TestPrepareDefaultDBURL(t *testing.T) {
	prepared, err := Prepare(nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got := prepared.Requirement(); got != (Requirement{ReadWrite: true}) {
		t.Fatalf("requirement = %+v, want read-write", got)
	}
	assignments, err := prepared.Render(Values{UserName: "u", Password: "p", Database: "d"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := []Assignment{{Name: "DB_URL", Value: "postgres://u:p@localhost:5432/d"}}
	if !reflect.DeepEqual(assignments, want) {
		t.Fatalf("got %#v, want %#v", assignments, want)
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
