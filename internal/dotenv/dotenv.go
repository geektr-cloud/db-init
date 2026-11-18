// Package dotenv parses and formats the small dotenv dialect used by the
// Output Bundle.
//
// The parser accepts plain assignments, an optional POSIX "export" prefix,
// single- and double-quoted values (including multiline values), comments,
// and empty values. The formatter always emits deterministic double-quoted
// dotenv assignments or POSIX export assignments.
package dotenv

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

// Assignment is a single environment variable assignment.
type Assignment struct {
	Key   string
	Value string
}

// Parse parses dotenv data. Duplicate keys are allowed; the last value wins.
func Parse(data []byte) (map[string]string, error) {
	p := parser{src: string(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))}
	values := make(map[string]string)
	for {
		p.skipSpaceAndNewlines()
		if p.eof() {
			return values, nil
		}
		if p.peek() == '#' {
			p.skipLine()
			continue
		}
		if p.consumeKeyword("export") {
			if !p.eof() && !isHorizontalSpace(p.peek()) {
				return nil, p.errorf("invalid export statement")
			}
			p.skipHorizontalSpace()
		}

		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		p.skipHorizontalSpace()
		if p.eof() || p.peek() != '=' {
			return nil, p.errorf("expected '=' after %q", key)
		}
		p.advance()
		p.skipHorizontalSpace()

		value, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		p.skipHorizontalSpace()
		if !p.eof() && p.peek() != '\n' && p.peek() != '\r' {
			if p.peek() == '#' {
				p.skipLine()
			} else {
				return nil, p.errorf("unexpected trailing characters after value")
			}
		}
		p.consumeNewline()
		values[key] = value
	}
}

// Format renders assignments as dotenv lines. Every value is double-quoted and
// escaped so that it round-trips through Parse.
func Format(assignments []Assignment) ([]byte, error) {
	var b strings.Builder
	for _, a := range assignments {
		if !ValidKey(a.Key) {
			return nil, fmt.Errorf("dotenv: invalid key %q", a.Key)
		}
		b.WriteString(a.Key)
		b.WriteByte('=')
		writeDoubleQuoted(&b, a.Value)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

// FormatPOSIX renders assignments as POSIX shell export statements.
func FormatPOSIX(assignments []Assignment) ([]byte, error) {
	var b strings.Builder
	for _, a := range assignments {
		if !ValidKey(a.Key) {
			return nil, fmt.Errorf("dotenv: invalid key %q", a.Key)
		}
		b.WriteString("export ")
		b.WriteString(a.Key)
		b.WriteByte('=')
		writePOSIXSingleQuoted(&b, a.Value)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

// ValidKey reports whether key is a POSIX-style environment variable name.
func ValidKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

// Append appends source to destination, inserting newlines where needed so
// that the two files remain line-separated. It creates destination when it
// does not exist.
func Append(destination, source string) error {
	src, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if len(src) == 0 {
		f, err := os.OpenFile(destination, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		return f.Close()
	}

	f, err := os.OpenFile(destination, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
	}
	if _, err := f.Write(src); err != nil {
		return err
	}
	if src[len(src)-1] != '\n' {
		if _, err := f.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

func writeDoubleQuoted(b *strings.Builder, value string) {
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

func writePOSIXSingleQuoted(b *strings.Builder, value string) {
	b.WriteByte('\'')
	for _, r := range value {
		if r == '\'' {
			b.WriteString(`'\''`)
			continue
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
}

type parser struct {
	src string
	pos int
}

func (p *parser) eof() bool    { return p.pos >= len(p.src) }
func (p *parser) peek() byte   { return p.src[p.pos] }
func (p *parser) advance()     { p.pos++ }
func (p *parser) rest() string { return p.src[p.pos:] }

func (p *parser) line() int {
	return 1 + strings.Count(p.src[:p.pos], "\n")
}

func (p *parser) errorf(format string, args ...any) error {
	return fmt.Errorf("dotenv: line %d: %s", p.line(), fmt.Sprintf(format, args...))
}

func (p *parser) skipHorizontalSpace() {
	for !p.eof() && isHorizontalSpace(p.peek()) {
		p.advance()
	}
}

func (p *parser) skipSpaceAndNewlines() {
	for !p.eof() {
		switch p.peek() {
		case ' ', '\t', '\r', '\n':
			p.advance()
		default:
			return
		}
	}
}

func (p *parser) skipLine() {
	for !p.eof() && p.peek() != '\n' && p.peek() != '\r' {
		p.advance()
	}
	p.consumeNewline()
}

func (p *parser) consumeNewline() {
	if p.eof() {
		return
	}
	if p.peek() == '\r' {
		p.advance()
		if !p.eof() && p.peek() == '\n' {
			p.advance()
		}
		return
	}
	if p.peek() == '\n' {
		p.advance()
	}
}

func (p *parser) consumeKeyword(keyword string) bool {
	if !strings.HasPrefix(p.rest(), keyword) {
		return false
	}
	next := p.pos + len(keyword)
	if next < len(p.src) && !isHorizontalSpace(p.src[next]) {
		return false
	}
	p.pos = next
	return true
}

func (p *parser) parseKey() (string, error) {
	start := p.pos
	for !p.eof() && isKeyChar(p.peek()) {
		p.advance()
	}
	key := p.src[start:p.pos]
	if key == "" {
		return "", p.errorf("invalid key")
	}
	if key[0] >= '0' && key[0] <= '9' {
		return "", p.errorf("invalid key %q", key)
	}
	return key, nil
}

func (p *parser) parseValue() (string, error) {
	if p.eof() {
		return "", nil
	}
	switch p.peek() {
	case '\'':
		return p.parseSingleQuoted()
	case '"':
		return p.parseDoubleQuoted()
	case '\n', '\r', '#':
		return "", nil
	default:
		return p.parseUnquoted()
	}
}

func (p *parser) parseUnquoted() (string, error) {
	start := p.pos
	end := p.pos
	previous := byte(0)
	for !p.eof() {
		c := p.peek()
		if c == '\n' || c == '\r' {
			break
		}
		if c == '#' && (end == start || isHorizontalSpace(previous)) {
			break
		}
		p.advance()
		if c != ' ' && c != '\t' {
			end = p.pos
		}
		previous = c
	}
	return strings.TrimSpace(p.src[start:end]), nil
}

func (p *parser) parseSingleQuoted() (string, error) {
	p.advance() // opening quote
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		p.advance()
		if c == '\'' {
			return b.String(), nil
		}
		b.WriteByte(c)
	}
	return "", p.errorf("unterminated single-quoted value")
}

func (p *parser) parseDoubleQuoted() (string, error) {
	p.advance() // opening quote
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		p.advance()
		switch c {
		case '"':
			return b.String(), nil
		case '\\':
			if p.eof() {
				return "", p.errorf("unterminated escape sequence")
			}
			escaped := p.peek()
			p.advance()
			switch escaped {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				b.WriteByte(escaped)
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", p.errorf("unterminated double-quoted value")
}

func isHorizontalSpace(c byte) bool { return c == ' ' || c == '\t' }

func isKeyChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
