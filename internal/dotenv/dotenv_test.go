package dotenv

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParsePlainAssignments(t *testing.T) {
	input := "# comment\n\nFOO=bar\nEMPTY=\nSPACED = value with spaces \n"
	got, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{
		"FOO":    "bar",
		"EMPTY":  "",
		"SPACED": "value with spaces",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestParseQuotedValues(t *testing.T) {
	input := `SINGLE='a b $c'
DOUBLE="a b $c"
ESCAPES="quote: \" slash: \\ newline:\n tab:\t"
MULTILINE="first
second"
HASH="value # not comment" # trailing comment
`
	got, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{
		"SINGLE":    "a b $c",
		"DOUBLE":    "a b $c",
		"ESCAPES":   "quote: \" slash: \\ newline:\n tab:\t",
		"MULTILINE": "first\nsecond",
		"HASH":      "value # not comment",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestParseExportAndCRLF(t *testing.T) {
	input := "export FOO=bar\r\nexport\tBAZ=\"qux\"\r\n"
	got, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{"FOO": "bar", "BAZ": "qux"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestParseUnquotedCommentsAndEmpty(t *testing.T) {
	input := "A=value # comment\nB=value#literal\nC= # comment\nD=\n"
	got, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{"A": "value", "B": "value#literal", "C": "", "D": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestParseDuplicateLastWinsAndBOM(t *testing.T) {
	input := "\xef\xbb\xbfA=one\nA=two\n"
	got, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got["A"] != "two" {
		t.Fatalf("got %q, want two", got["A"])
	}
}

func TestParseInvalid(t *testing.T) {
	tests := []string{
		"NO_EQUALS",
		"=value",
		"1KEY=value",
		"KEY-NAME=value",
		"KEY='unterminated",
		"KEY=\"unterminated",
		"KEY=\"bad\\",
		"KEY=\"ok\" trailing",
	}
	for _, input := range tests {
		t.Run(input, func(t *testing.T) {
			if _, err := Parse([]byte(input)); err == nil {
				t.Fatalf("Parse(%q) succeeded, want error", input)
			}
		})
	}
}

func TestFormatRoundTrip(t *testing.T) {
	assignments := []Assignment{
		{Key: "PLAIN", Value: "value"},
		{Key: "QUOTES", Value: `a"b\c'd`},
		{Key: "CONTROL", Value: "line\nsecond\ttab\rcr"},
		{Key: "EMPTY", Value: ""},
		{Key: "DOLLAR", Value: "$HOME ${X}"},
	}
	data, err := Format(assignments)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse(formatted): %v", err)
	}
	for _, assignment := range assignments {
		if got[assignment.Key] != assignment.Value {
			t.Errorf("%s: got %q, want %q", assignment.Key, got[assignment.Key], assignment.Value)
		}
	}
}

func TestFormatPOSIX(t *testing.T) {
	data, err := FormatPOSIX([]Assignment{
		{Key: "PLAIN", Value: "value"},
		{Key: "QUOTE", Value: "a'b"},
		{Key: "NEWLINE", Value: "a\nb"},
	})
	if err != nil {
		t.Fatalf("FormatPOSIX: %v", err)
	}
	want := "export PLAIN='value'\nexport QUOTE='a'\\''b'\nexport NEWLINE='a\nb'\n"
	if string(data) != want {
		t.Fatalf("got %q, want %q", data, want)
	}
}

func TestFormatRejectsInvalidKey(t *testing.T) {
	if _, err := Format([]Assignment{{Key: "BAD-NAME", Value: "x"}}); err == nil {
		t.Fatal("Format accepted invalid key")
	}
	if _, err := FormatPOSIX([]Assignment{{Key: "", Value: "x"}}); err == nil {
		t.Fatal("FormatPOSIX accepted empty key")
	}
}

func TestValidKey(t *testing.T) {
	valid := []string{"A", "_A", "A1", "a_b"}
	invalid := []string{"", "1A", "A-B", "A.B", "A B"}
	for _, key := range valid {
		if !ValidKey(key) {
			t.Errorf("ValidKey(%q) = false", key)
		}
	}
	for _, key := range invalid {
		if ValidKey(key) {
			t.Errorf("ValidKey(%q) = true", key)
		}
	}
}

func TestAppend(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.env")
	destination := filepath.Join(dir, "destination.env")

	if err := os.WriteFile(source, []byte("B=two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(destination, source); err != nil {
		t.Fatalf("Append new: %v", err)
	}
	data, _ := os.ReadFile(destination)
	if string(data) != "B=two\n" {
		t.Fatalf("after create: %q", data)
	}

	if err := os.WriteFile(source, []byte("C=three"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("A=one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(destination, source); err != nil {
		t.Fatalf("Append existing: %v", err)
	}
	data, _ = os.ReadFile(destination)
	if string(data) != "A=one\nC=three\n" {
		t.Fatalf("after append: %q", data)
	}
}

func TestAppendEmptySourceCreatesDestination(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "empty.env")
	destination := filepath.Join(dir, "destination.env")
	if err := os.WriteFile(source, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(destination, source); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if _, err := os.Stat(destination); err != nil {
		t.Fatalf("destination not created: %v", err)
	}
}
