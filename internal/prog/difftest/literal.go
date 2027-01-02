package difftest

import (
	"encoding/hex"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

var (
	integerText = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	decimalText = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	floatText   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)
	uuidText    = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// temporal literals have one spelling per type. The fraction is optional.
var temporal = map[string]struct {
	shape  *regexp.Regexp
	layout string
}{
	"date":           {regexp.MustCompile(`^\d{4}-\d\d-\d\d$`), "2006-01-02"},
	"time":           {regexp.MustCompile(`^\d\d:\d\d:\d\d(\.\d{1,7})?$`), "15:04:05"},
	"local_datetime": {regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,7})?$`), "2006-01-02T15:04:05"},
	"datetimeoffset": {regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,7})?[-+]\d\d:\d\d$`), "2006-01-02T15:04:05-07:00"},
}

// literal reads the text of a YAML scalar as a value of the declared source
// type. Nothing is rounded or guessed: numbers keep their digits, and the
// kind of the scalar has to fit. The second result is a finding code.
func (f Field) literal(n *yaml.Node) (any, string) {
	t, err := f.domain()
	if err != nil {
		return nil, "type_not_supported"
	}
	if n.Kind != yaml.ScalarNode {
		return nil, "literal_expected"
	}
	tag := n.ShortTag()
	if tag == "!!null" {
		if n.Value != "null" {
			return nil, "null_must_be_explicit"
		}
		return nil, ""
	}
	var v any
	ok := false
	switch t.Kind {
	case "int", "uint":
		if tag == "!!int" && integerText.MatchString(n.Value) {
			x, err := strconv.ParseInt(n.Value, 10, 64)
			v, ok = x, err == nil
		}
	case "bool":
		v, ok = n.Value == "true", tag == "!!bool" && (n.Value == "true" || n.Value == "false")
	case "decimal", "money", "smallmoney":
		v, ok = n.Value, decimalText.MatchString(n.Value)
	case "float32", "float64":
		if floatText.MatchString(n.Value) {
			x, err := strconv.ParseFloat(n.Value, t.Width)
			v, ok = x, err == nil && !math.IsInf(x, 0)
		}
	case "text", "fixed_text":
		s := n.Value
		// Both servers pad CHAR. Only its full form is comparable.
		if t.Kind == "fixed_text" && utf8.RuneCountInString(s) < t.Width {
			s += strings.Repeat(" ", t.Width-utf8.RuneCountInString(s))
		}
		v, ok = s, tag == "!!str"
	case "binary", "varbinary", "rowversion":
		digits, found := strings.CutPrefix(n.Value, "0x")
		b, err := hex.DecodeString(digits)
		if t.Kind == "binary" && len(b) < t.Width {
			b = append(b, make([]byte, t.Width-len(b))...)
		}
		v, ok = b, found && err == nil && n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0
	case "uuid":
		if tag == "!!str" && uuidText.MatchString(n.Value) {
			b, err := hex.DecodeString(strings.ReplaceAll(n.Value, "-", ""))
			v, ok = b, err == nil
		}
	default:
		form, known := temporal[t.Kind]
		if known && form.shape.MatchString(n.Value) {
			x, err := time.Parse(form.layout, n.Value)
			v, ok = x, err == nil
		}
	}
	if !ok {
		return nil, "literal_type"
	}
	if t.Check(v) != nil {
		return nil, "literal_out_of_range"
	}
	return v, ""
}

// literalHint says how to write a value of this type.
func (f Field) literalHint() string {
	t, _ := f.domain()
	switch t.Kind {
	case "int", "uint":
		return "write a plain integer"
	case "bool":
		return "write true or false"
	case "decimal", "money", "smallmoney", "float32", "float64":
		return "write digits with an optional fraction"
	case "text", "fixed_text":
		return "write a quoted string"
	case "binary", "varbinary", "rowversion":
		return `write a quoted "0x..." string`
	case "uuid":
		return "write 8-4-4-4-12 hexadecimal digits"
	case "date":
		return "write YYYY-MM-DD"
	case "time":
		return `write a quoted "HH:MM:SS.fffffff"`
	case "local_datetime":
		return "write YYYY-MM-DDTHH:MM:SS.fffffff"
	case "datetimeoffset":
		return "write YYYY-MM-DDTHH:MM:SS.fffffff+HH:MM"
	}
	return ""
}

// text renders a comparison value for the private report.
func (f Field) text(v any) string {
	t, _ := f.domain()
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case []byte:
		return "0x" + hex.EncodeToString(x)
	case time.Time:
		layout := temporal[t.Kind].layout
		if t.Kind != "date" {
			layout = strings.Replace(layout, ":05", ":05.0000000", 1)
		}
		return x.Format(layout)
	}
	return ""
}
