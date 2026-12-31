package sqlsyntax

// IdentityColumn reads the single quoted INT/BIGINT identity column from
// DM8's catalog DDL. IDENT_SEED and IDENT_INCR apply to an entire table.
// Quoted names, comments and literals must never masquerade as a clause.
func IdentityColumn(ddl string) (name string, ok bool) {
	if len(ddl) > maxBytes {
		return "", false
	}
	defer func() {
		if v := recover(); v != nil {
			if _, rejected := v.(rejected); !rejected {
				panic(v)
			}
			name, ok = "", false
		}
	}()
	l := lexer{Source: Source{Dialect: SQLServer, SQL: ddl}}
	var prev, col, typ token
	for {
		t := l.next()
		if t.kind == "eof" {
			return name, ok
		}
		if t.key == "IDENTITY" {
			if ok || (prev.key != "(" && prev.key != ",") || col.kind != "quoted" || typ.key != "INT" && typ.key != "BIGINT" {
				return "", false
			}
			name, ok = col.text, true
		}
		prev, col, typ = col, typ, t
	}
}
