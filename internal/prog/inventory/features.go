package inventory

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// statementFeatures maps outline statement kinds to fingerprint codes.
var statementFeatures = map[string]string{
	"transaction": "transaction_control", "cursor": "cursor", "goto": "goto", "waitfor": "waitfor", "merge": "merge",
	"ddl": "ddl", "truncate": "ddl", "permission": "permission", "security_context": "security_context",
	"service_broker": "service_broker", "bulk_insert": "bulk_load", "raise": "raise", "try": "try_catch", "print": "print",
	"other": "administrative", "insert": "writes", "update": "writes", "delete": "writes",
	"text_pointer": "text_pointer",
}

var callFeatures = map[string]string{
	"session_context": "session_state", "context_info": "session_state", "scope_identity": "identity_value",
	"ident_current": "identity_value", "update": "update_columns", "columns_updated": "update_columns", "eventdata": "event_data",
	"object_id": "system_object", "object_name": "system_object", "db_name": "system_object", "user_name": "session_identity",
	"suser_sname": "session_identity", "suser_name": "session_identity", "original_login": "session_identity",
}

var variableFeatures = map[string]string{
	"@@rowcount": "row_count", "@@error": "error_number", "@@identity": "identity_value", "@@trancount": "transaction_control",
	"@@fetch_status": "cursor", "@@nestlevel": "session_state", "@@spid": "session_state", "@@datefirst": "session_state",
	"@@procid": "system_object",
}

// Options that leave results unchanged, or that the procedure rules handle.
var harmlessOptions = map[string]string{"NOCOUNT": "", "XACT_ABORT": "xact_abort"}

// observe derives features and the number of result sets from one outline.
func observe(o *outline.Outline, tokens []sqlsyntax.Token) ([]string, int) {
	features := map[string]bool{}
	add := func(code string) {
		if code != "" {
			features[code] = true
		}
	}
	routine := o.Object.Kind == "procedure" || o.Object.Kind == "trigger"
	sets := 0
	looped := map[string]bool{}
	for _, b := range o.Branches {
		looped[b.ID] = b.Kind == "loop" && b.Role == "body" || looped[b.Parent]
		if b.Kind == "loop" {
			add("loop")
		}
	}
	for _, s := range o.Statements {
		add(statementFeatures[s.Kind])
		inside := tokensIn(tokens, s.At)
		returns := s.Kind == "select"
		switch s.Kind {
		case "insert", "update", "delete", "merge":
			if i := slices.IndexFunc(inside, func(t sqlsyntax.Token) bool { return t.Key == "OUTPUT" }); i >= 0 {
				add("output_clause")
				returns = !slices.ContainsFunc(inside[i:], func(t sqlsyntax.Token) bool { return t.Key == "INTO" })
			}
		case "set_option":
			if code, ok := "", false; len(inside) > 1 {
				if code, ok = harmlessOptions[inside[1].Key]; ok {
					add(code)
				} else {
					add("session_option")
				}
			}
		}
		if routine && returns {
			if sets++; looped[s.Branch] {
				sets++ // one statement, any number of results
			}
		}
	}
	if sets > 0 {
		add("result_set")
	}
	if sets > 1 {
		add("multiple_result_sets")
	}
	created := map[string]bool{}
	for _, a := range o.Accesses {
		switch a.Kind {
		case "temp_table":
			add("temp_table")
			if a.Mode == "ddl" || a.Op == "select_into" {
				created[strings.ToLower(strings.Join(a.Name, "."))] = true
			}
		case "table_variable":
			add("table_variable")
		}
		if a.Mode == "sequence" {
			add("sequence_value")
		}
	}
	for _, a := range o.Accesses {
		if a.Kind == "temp_table" && !created[strings.ToLower(strings.Join(a.Name, "."))] {
			add("session_state") // the table belongs to the caller
		}
	}
	for _, c := range o.Calls {
		if c.Resolution == outline.Builtin {
			if c.Kind == "method" {
				add("xml_method")
			} else {
				add(callFeatures[strings.ToLower(strings.Join(c.Name, "."))])
			}
		}
		if c.Reason == "clr_method" {
			add("clr_method")
		} else if c.Resolution == outline.Unresolved && c.Reason != "cross_database_or_method" && len(c.Name) < 4 {
			add("unresolved_call")
		}
		if len(c.Name) > 0 && strings.EqualFold(c.Name[len(c.Name)-1], "sp_set_session_context") {
			add("session_state")
		}
	}
	for _, d := range o.Dynamic {
		switch {
		case len(d.Name) > 0 && strings.HasPrefix(strings.ToLower(d.Name[len(d.Name)-1]), "xp_"):
			add("extended_procedure")
		case d.Kind == "remote_query":
			add("linked_server")
		default:
			add("dynamic_sql")
		}
	}
	for _, t := range tokens {
		if t.Kind == sqlsyntax.TokenVariable {
			add(variableFeatures[strings.ToLower(t.Text)])
		}
	}
	out := make([]string, 0, len(features))
	for code := range features {
		out = append(out, code)
	}
	slices.Sort(out)
	return out, sets
}

func tokensIn(tokens []sqlsyntax.Token, at outline.At) []sqlsyntax.Token {
	i, _ := slices.BinarySearchFunc(tokens, at.Start, func(t sqlsyntax.Token, n int) int { return t.Start - n })
	j := i
	for j < len(tokens) && tokens[j].Start < at.End {
		j++
	}
	return tokens[i:j]
}
