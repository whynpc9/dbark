package difftest

import (
	"bytes"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/lint"
)

const (
	maxCases    = 500
	maxRows     = 1000 // per case
	maxFindings = 100
)

// Observations that a case may declare.
const (
	Return = "return"
	Error  = "error"
)

// Procedures have a different observation contract.
var procedureFields = map[string]bool{"out_params": true, "result_sets": true, "tables": true, "rowcount": true}

// Case is one call with the complete content of every table it may read.
type Case struct {
	File, Name string
	// Values follow the contract's parameters. Omitted ones use the default.
	Arguments  []any
	Omitted    []bool
	Rows       [][][]any // per contract table, full rows
	DML        []DML
	Observe    map[string]bool
	Sets       []string // one order policy per expected result set
	CountParam string   // source OUTPUT parameter, empty for the statement count
	Message    string   // fragment that a user-raised error must contain
	Covers     []string
	Masked     map[string]string // observation and the stated reason
	// Hash covers the meaning of the case. Comments do not change it.
	Hash string
}

type Suite struct {
	Hash     string
	Cases    []Case
	Findings []lint.Finding
}

type parser struct {
	contract *Contract
	file     string
	suite    *Suite
	names    map[string]bool
}

// stop ends one file after a structural error.
type stop struct{}

// Parse checks every file before anything runs. hash identifies the exact
// bytes of the suite. A single finding makes the whole suite unusable.
func (c *Contract) Parse(files map[string][]byte, strangers []string, hash string) Suite {
	s := Suite{Hash: hash, Findings: []lint.Finding{}}
	p := &parser{contract: c, suite: &s, names: map[string]bool{}}
	for _, name := range strangers {
		p.file = name
		p.report(nil, "unexpected_file", "", "only plain *.yaml files belong in tests/")
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		p.file = name
		p.parse(files[name])
	}
	if len(files) == 0 && len(strangers) == 0 {
		p.file = "tests"
		p.report(nil, "missing_tests", "", "write tests/*.yaml first")
	}
	if len(s.Cases) > maxCases {
		p.report(nil, "too_many_cases", "", "")
	}
	if len(s.Findings) > maxFindings {
		s.Findings = s.Findings[:maxFindings]
	}
	return s
}

// report never quotes a value. name is an identifier that the plan knows or
// that has the shape of one.
func (p *parser) report(n *yaml.Node, code, name, hint string) {
	f := lint.Finding{Code: code, File: p.file, Line: 1, Column: 1, Hint: hint}
	if n != nil && n.Line > 0 {
		f.Line, f.Column = n.Line, n.Column
	}
	if identifier.MatchString(name) {
		f.Name = name
	}
	p.suite.Findings = append(p.suite.Findings, f)
}

var (
	identifier = regexp.MustCompile(`^[\pL_][\pL\pN_.]{0,127}$`)
	caseName   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

func (p *parser) fail(n *yaml.Node, code, name, hint string) {
	p.report(n, code, name, hint)
	panic(stop{})
}

func (p *parser) parse(text []byte) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(stop); !ok {
				panic(r)
			}
		}
	}()
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(text))
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 {
		p.fail(nil, "invalid_yaml", "", "")
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		p.fail(nil, "one_document_expected", "", "")
	}
	p.plain(&doc)
	top := p.fields(doc.Content[0], "format_version", "object", "cases")
	version := strconv.Itoa(ScalarCaseVersion)
	if p.procedure() {
		version = strconv.Itoa(ProcedureCaseVersion)
	} else if p.contract.Trigger != nil {
		version = strconv.Itoa(TriggerCaseVersion)
	}
	if v := top["format_version"]; v == nil || v.ShortTag() != "!!int" || v.Value != version {
		p.fail(v, "unsupported_format_version", "", "use format_version "+version+" for this object kind")
	}
	if v := top["object"]; v == nil || v.ShortTag() != "!!str" || !p.contract.namedObject(v.Value) {
		p.fail(v, "wrong_object", "", "write the source name of this object")
	}
	list := top["cases"]
	if list == nil || list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		p.fail(list, "missing_cases", "", "")
	}
	for _, n := range list.Content {
		p.test(n)
	}
}

// plain refuses YAML features that could hide or share content.
func (p *parser) plain(n *yaml.Node) {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 || n.ShortTag() == "!!merge" {
		p.fail(n, "yaml_feature_not_allowed", "", "no anchors, aliases, merges or explicit tags")
	}
	for _, c := range n.Content {
		p.plain(c)
	}
}

// pairs lists the entries of a mapping and refuses repeated keys.
func (p *parser) pairs(n *yaml.Node) [][2]*yaml.Node {
	if n.Kind != yaml.MappingNode {
		p.fail(n, "mapping_expected", "", "")
	}
	seen := map[string]bool{}
	var out [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode || seen[k.Value] {
			p.fail(k, "duplicate_field", k.Value, "")
		}
		seen[k.Value] = true
		out = append(out, [2]*yaml.Node{k, n.Content[i+1]})
	}
	return out
}

func (p *parser) fields(n *yaml.Node, known ...string) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	for _, kv := range p.pairs(n) {
		if !slices.Contains(known, kv[0].Value) {
			if !p.contract.HasEffects() && procedureFields[kv[0].Value] {
				p.fail(kv[0], "observation_not_supported", kv[0].Value, "scalar functions have return and error only")
			}
			p.fail(kv[0], "unknown_field", kv[0].Value, "allowed: "+strings.Join(known, ", "))
		}
		out[kv[0].Value] = kv[1]
	}
	return out
}

func named(text, schema, name string) bool {
	return text == schema+"."+name || text == catalog.QuoteSQLServer(schema)+"."+catalog.QuoteSQLServer(name)
}

func (p *parser) test(n *yaml.Node) {
	c := p.contract
	f := p.fields(n, "name", "fixture", "call", "observe", "covers", "nondeterministic")
	k := Case{File: p.file, Observe: map[string]bool{}, Covers: []string{}, Masked: map[string]string{}}
	if v := f["name"]; v == nil || !caseName.MatchString(v.Value) {
		p.fail(orNode(v, n), "invalid_case_name", "", "use lower case letters, digits, - and _")
	} else if k.Name = v.Value; p.names[k.Name] {
		p.fail(v, "duplicate_case_name", "", "names are unique across all files")
	}
	p.names[k.Name] = true
	if f["call"] == nil {
		p.fail(n, "missing_call", "", "")
	}
	if c.Trigger != nil {
		k.DML = p.dml(c.Trigger, f["call"])
	} else {
		p.call(&k, f["call"])
	}
	p.fixture(&k, f["fixture"])
	if f["observe"] == nil {
		p.fail(n, "missing_observe", "", "declare return, error or both")
	}
	if c.Trigger != nil {
		p.triggerObservations(&k, f["observe"])
	} else if p.procedure() {
		p.observations(&k, f["observe"])
	} else {
		for name, v := range p.fields(f["observe"], Return, Error) {
			k.Observe[name] = true
			if v.Kind == yaml.ScalarNode && v.ShortTag() == "!!bool" && v.Value == "true" {
				continue
			}
			if name != Error {
				p.fail(v, "invalid_observation", name, "write true")
			}
			p.message(&k, v)
		}
	}
	if len(k.Observe) == 0 {
		p.fail(f["observe"], "missing_observe", "", "declare return, error or both")
	}
	if v := f["covers"]; v != nil {
		if v.Kind != yaml.SequenceNode {
			p.fail(v, "list_expected", "covers", "")
		}
		for _, id := range v.Content {
			if _, ok := c.Outline.Branch(id.Value); !ok {
				p.report(id, "unknown_branch", "", "take ids from outline.json of this object")
			} else if slices.Contains(k.Covers, id.Value) {
				p.report(id, "duplicate_branch", "", "")
			} else {
				k.Covers = append(k.Covers, id.Value)
			}
		}
	}
	if v := f["nondeterministic"]; v != nil {
		for _, kv := range p.pairs(v) {
			if c.HasEffects() || kv[0].Value != Return {
				p.fail(kv[0], "not_maskable", kv[0].Value, "only return can be nondeterministic here")
			}
			if kv[1].ShortTag() != "!!str" || !reasonText(kv[1].Value) {
				p.fail(kv[1], "missing_reason", kv[0].Value, "say why the value cannot repeat")
			}
			k.Masked[kv[0].Value] = kv[1].Value
		}
	}
	hash, err := artifact.Hash(meaning(n))
	if err != nil {
		p.fail(n, "invalid_yaml", "", "")
	}
	k.Hash = hash
	p.suite.Cases = append(p.suite.Cases, k)
}

func reasonText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1000 && !strings.ContainsFunc(s, unicode.IsControl)
}

func orNode(a, b *yaml.Node) *yaml.Node {
	if a != nil {
		return a
	}
	return b
}

// meaning drops comments, layout and quoting. The tag stays, because "1" and
// 1 are different literals.
func meaning(n *yaml.Node) any {
	if n.Kind == yaml.ScalarNode {
		return []string{n.ShortTag(), n.Value}
	}
	out := []any{int(n.Kind)}
	for _, c := range n.Content {
		out = append(out, meaning(c))
	}
	return out
}

func (p *parser) value(f Field, n *yaml.Node) any {
	v, code := f.literal(n)
	if code != "" {
		hint := ""
		if code == "literal_type" || code == "literal_expected" {
			hint = f.literalHint()
		} else if code == "null_must_be_explicit" {
			hint = "write null"
		}
		p.report(n, code, f.Source, hint)
	}
	return v
}

func (p *parser) call(k *Case, n *yaml.Node) {
	params := p.contract.Parameters
	k.Arguments, k.Omitted = make([]any, len(params)), make([]bool, len(params))
	given := make([]bool, len(params))
	if args := p.fields(n, "arguments")["arguments"]; args != nil {
		for _, kv := range p.pairs(args) {
			name := strings.TrimPrefix(kv[0].Value, "@")
			i := slices.IndexFunc(params, func(f Field) bool { return f.Source == name })
			if i < 0 {
				p.report(kv[0], "unknown_parameter", name, "use source_name from context.json")
				continue
			}
			if given[i] {
				p.report(kv[0], "duplicate_field", name, "")
			}
			given[i], k.Arguments[i] = true, p.value(params[i], kv[1])
		}
	}
	for i, f := range params {
		if given[i] {
			continue
		}
		if k.Omitted[i] = f.HasDefault && !f.Output; !k.Omitted[i] {
			p.report(n, "missing_argument", f.Source, "only parameters with a default may be omitted")
		}
	}
}

// fixture gives every table of the object its full content. What a case does
// not mention is empty on both sides.
func (p *parser) fixture(k *Case, n *yaml.Node) {
	tables := p.contract.Tables
	k.Rows = make([][][]any, len(tables))
	if n == nil {
		return
	}
	total := 0
	seen := map[int]bool{}
	for _, kv := range p.pairs(n) {
		i := slices.IndexFunc(tables, func(t Table) bool { return named(kv[0].Value, t.Schema, t.Name) })
		if i < 0 {
			p.report(kv[0], "unknown_table", kv[0].Value, "the routine does not use this table")
			continue
		}
		if seen[i] {
			p.fail(kv[0], "duplicate_field", kv[0].Value, "")
		}
		seen[i] = true
		if kv[1].Kind != yaml.SequenceNode {
			p.fail(kv[1], "list_expected", kv[0].Value, "write one mapping per row, or []")
		}
		if total += len(kv[1].Content); total > maxRows {
			p.fail(kv[1], "too_many_rows", kv[0].Value, "")
		}
		for _, r := range kv[1].Content {
			k.Rows[i] = append(k.Rows[i], p.row(tables[i], r))
		}
	}
}

func (p *parser) row(t Table, n *yaml.Node) []any {
	out := make([]any, len(t.Columns))
	given := make([]bool, len(t.Columns))
	for _, kv := range p.pairs(n) {
		i := slices.IndexFunc(t.Columns, func(f Field) bool { return f.Source == kv[0].Value })
		if i < 0 {
			p.report(kv[0], "unknown_column", kv[0].Value, "")
			continue
		}
		f := t.Columns[i]
		if f.Computed {
			p.report(kv[0], "computed_column", f.Source, "the server derives it")
		}
		given[i], out[i] = true, p.value(f, kv[1])
		if out[i] == nil && !f.Column.Nullable && kv[1].ShortTag() == "!!null" {
			p.report(kv[1], "column_not_nullable", f.Source, "")
		}
	}
	for i, f := range t.Columns {
		if f.RowVersion {
			p.report(n, "rowversion_not_supported", f.Source, "the source assigns its own value, so rows cannot match")
		} else if !given[i] && !f.Computed && !f.Column.Nullable {
			p.report(n, "missing_column", f.Source, "defaults are not applied, state the value")
		}
	}
	return out
}
