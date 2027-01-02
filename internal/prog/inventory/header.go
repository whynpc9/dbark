package inventory

import "github.com/whynpc9/dbark/internal/sqlsyntax"

// defaulted names the parameters with a default. sys.parameters reports it
// for CLR routines only, so the header is the only source for T-SQL.
func defaulted(tokens []sqlsyntax.Token) map[string]bool {
	out := map[string]bool{}
	depth, name := 0, ""
	for i, t := range tokens {
		switch {
		case t.Key == "(":
			depth++
		case t.Key == ")":
			depth--
		case t.Kind == sqlsyntax.TokenVariable && depth <= 1 && (i == 0 || tokens[i-1].Key == "," || tokens[i-1].Key == "(" || name == ""):
			name = t.Text
		case t.Key == "=" && depth <= 1 && name != "":
			out[name] = true
		case t.Key == "RETURNS" || t.Key == "WITH" && depth == 0 || t.Key == "BEGIN":
			return out
		case t.Key == "AS" && depth == 0 && tokens[i-1].Kind != sqlsyntax.TokenVariable:
			return out
		}
	}
	return out
}

// split reads a multi-part name such as a synonym's base object.
func split(name string) []string {
	var out []string
	for i, t := range sqlsyntax.Tokens(sqlsyntax.SQLServer, name, sqlsyntax.Modes{}) {
		switch {
		case i%2 == 0 && (t.Kind == sqlsyntax.TokenWord || t.Kind == sqlsyntax.TokenQuoted):
			out = append(out, t.Text)
		case i%2 == 1 && t.Key == ".":
		case i%2 == 0 && t.Key == ".": // server..name omits the default schema
			return nil
		default:
			return nil
		}
	}
	return out
}
