// Package render parses Credential Templates and renders their values.
package render

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
)

// Values are the inputs available to Credential Templates.
type Values struct {
	UserName   string
	Password   string
	RoUser     string
	RoPassword string
	Host       string
	Port       uint16
	Database   string
}

// Template is a single named output template.
type Template struct {
	Name   string
	Source string
}

// Assignment is a rendered output variable.
type Assignment struct {
	Name  string
	Value string
}

// Requirement reports which roles the templates reference.
type Requirement struct {
	ReadWrite bool
	ReadOnly  bool
}

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ParseTemplates validates raw NAME=TEMPLATE specifications, rejects duplicate
// output names, and returns them sorted by name.
func ParseTemplates(specs []string) ([]Template, error) {
	templates := make([]Template, 0, len(specs))
	seen := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		name, source, ok := strings.Cut(spec, "=")
		if !ok {
			return nil, fmt.Errorf("invalid template %q: expected NAME=TEMPLATE", spec)
		}
		name = strings.TrimSpace(name)
		if !namePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid template name %q", name)
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("duplicate template name %q", name)
		}
		seen[name] = struct{}{}
		templates = append(templates, Template{Name: name, Source: source})
	}
	sort.Slice(templates, func(i, j int) bool { return templates[i].Name < templates[j].Name })
	return templates, nil
}

// FromEnv converts sorted environment entries into templates. Names are the
// environment variable suffixes after prefix.
func FromEnv(environ []string, prefix string) ([]Template, error) {
	var specs []string
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.HasPrefix(key, prefix) {
			continue
		}
		name := strings.TrimPrefix(key, prefix)
		specs = append(specs, name+"="+value)
	}
	return ParseTemplates(specs)
}

// Prepared is a validated set of Credential Templates. Prepare constructs it;
// the zero value is not renderable, so callers cannot skip preparation.
type Prepared struct {
	compiled    []*template.Template
	requirement Requirement
	defaultURL  bool
	ready       bool
}

// Prepare compiles every template, validates its syntax against the allowed
// variables, executes it with empty values, and derives which roles are
// referenced. With no templates it records the default DB_URL output, which
// needs the read-write role. All template errors are therefore detected before
// Initialization connects to Upstream, and the compiled templates are retained
// for later rendering. A failed preparation returns no renderable result.
func Prepare(templates []Template) (*Prepared, error) {
	sorted := append([]Template(nil), templates...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	prepared := &Prepared{
		compiled:   make([]*template.Template, 0, len(sorted)),
		defaultURL: len(sorted) == 0,
	}
	if prepared.defaultURL {
		prepared.requirement.ReadWrite = true
	}
	seen := make(map[string]struct{}, len(sorted))
	for _, tmpl := range sorted {
		if _, exists := seen[tmpl.Name]; exists {
			return nil, fmt.Errorf("duplicate template name %q", tmpl.Name)
		}
		seen[tmpl.Name] = struct{}{}
		t, err := template.New(tmpl.Name).
			Funcs(funcMap(Values{})).
			Option("missingkey=error").
			Parse(tmpl.Source)
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", tmpl.Name, err)
		}
		if err := walk(t.Tree.Root, &prepared.requirement); err != nil {
			return nil, fmt.Errorf("template %q: %w", tmpl.Name, err)
		}
		var discard strings.Builder
		if err := t.Execute(&discard, nil); err != nil {
			return nil, fmt.Errorf("template %q: %w", tmpl.Name, err)
		}
		prepared.compiled = append(prepared.compiled, t)
	}
	prepared.ready = true
	return prepared, nil
}

// Requirement reports which roles the prepared templates reference. The
// default DB_URL output requires the read-write role.
func (p *Prepared) Requirement() Requirement {
	if p == nil {
		return Requirement{}
	}
	return p.requirement
}

// Render executes the prepared templates with values and returns sorted
// assignments. Each template is cloned before its functions are rebound, so
// rendering the same Prepared result concurrently never shares mutable
// execution state.
func (p *Prepared) Render(values Values) ([]Assignment, error) {
	if p == nil || !p.ready {
		return nil, fmt.Errorf("render: templates were not prepared")
	}
	if p.defaultURL {
		return []Assignment{{Name: "DB_URL", Value: DBURL(values)}}, nil
	}
	assignments := make([]Assignment, 0, len(p.compiled))
	for _, base := range p.compiled {
		t, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", base.Name(), err)
		}
		t.Funcs(funcMap(values))
		var b strings.Builder
		if err := t.Execute(&b, nil); err != nil {
			return nil, fmt.Errorf("template %q: %w", base.Name(), err)
		}
		assignments = append(assignments, Assignment{Name: base.Name(), Value: b.String()})
	}
	return assignments, nil
}

// DBURL renders a standard PostgreSQL URL for the read-write role.
func DBURL(values Values) string {
	host := values.Host
	if host == "" {
		host = "localhost"
	}
	port := values.Port
	if port == 0 {
		port = 5432
	}
	return "postgres://" +
		url.UserPassword(values.UserName, values.Password).String() +
		"@" + net.JoinHostPort(host, strconv.Itoa(int(port))) +
		"/" + url.PathEscape(values.Database)
}

func funcMap(values Values) template.FuncMap {
	return template.FuncMap{
		"UserName":   func() string { return values.UserName },
		"Password":   func() string { return values.Password },
		"RoUser":     func() string { return values.RoUser },
		"RoPassword": func() string { return values.RoPassword },
		"Host":       func() string { return values.Host },
		"Port":       func() string { return strconv.FormatUint(uint64(values.Port), 10) },
		"Database":   func() string { return values.Database },
	}
}

func walk(node parse.Node, requirement *Requirement) error {
	switch n := node.(type) {
	case nil:
		return nil
	case *parse.ListNode:
		for _, child := range n.Nodes {
			if err := walk(child, requirement); err != nil {
				return err
			}
		}
		return nil
	case *parse.TextNode, *parse.CommentNode:
		return nil
	case *parse.ActionNode:
		return walk(n.Pipe, requirement)
	case *parse.PipeNode:
		for _, decl := range n.Decl {
			if err := walk(decl, requirement); err != nil {
				return err
			}
		}
		for _, command := range n.Cmds {
			if err := walk(command, requirement); err != nil {
				return err
			}
		}
		return nil
	case *parse.CommandNode:
		for _, arg := range n.Args {
			if err := walk(arg, requirement); err != nil {
				return err
			}
		}
		return nil
	case *parse.IdentifierNode:
		switch n.Ident {
		case "UserName", "Password":
			requirement.ReadWrite = true
		case "RoUser", "RoPassword":
			requirement.ReadOnly = true
		case "Host", "Port", "Database":
		default:
			return fmt.Errorf("unknown variable %q", n.Ident)
		}
		return nil
	case *parse.IfNode:
		if err := walk(n.Pipe, requirement); err != nil {
			return err
		}
		if err := walk(n.List, requirement); err != nil {
			return err
		}
		return walk(n.ElseList, requirement)
	case *parse.RangeNode:
		if err := walk(n.Pipe, requirement); err != nil {
			return err
		}
		if err := walk(n.List, requirement); err != nil {
			return err
		}
		return walk(n.ElseList, requirement)
	case *parse.WithNode:
		if err := walk(n.Pipe, requirement); err != nil {
			return err
		}
		if err := walk(n.List, requirement); err != nil {
			return err
		}
		return walk(n.ElseList, requirement)
	case *parse.StringNode, *parse.NumberNode, *parse.BoolNode, *parse.NilNode:
		return nil
	case *parse.FieldNode, *parse.VariableNode, *parse.ChainNode, *parse.DotNode:
		return fmt.Errorf("unsupported expression %q: use the named variables", node.String())
	case *parse.TemplateNode:
		return fmt.Errorf("unsupported template invocation %q", n.Name)
	case *parse.BreakNode, *parse.ContinueNode:
		return fmt.Errorf("unsupported control statement %q", node.String())
	default:
		return fmt.Errorf("unsupported template construct %T", node)
	}
}
