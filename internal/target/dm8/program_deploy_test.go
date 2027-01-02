//go:build dm8

package dm8

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
)

func TestProgramStatementUsesOnlyTheApprovedFunction(t *testing.T) {
	const name = `a"b`
	source := `-- user notes
/* draft */
CREATE FUNCTION "a""b"(i INT) RETURN INT AS BEGIN RETURN i; END;
`
	u := deploy.Unit{Name: name, TargetSQLHash: artifact.SHA256([]byte(source))}
	mark := strings.Repeat("a", 64)
	stmt, hash, err := programSQL(u, []byte(source), mark)
	if err != nil || !strings.HasPrefix(stmt, `CREATE FUNCTION "a""b" /*dbark_prog_`) || !strings.HasSuffix(stmt, `(i INT) RETURN INT AS BEGIN RETURN i; END;
`) {
		t.Fatal("renderer changed the statement")
	}
	stored := strings.Replace(stmt, "CREATE FUNCTION", "CREATE OR REPLACE FUNCTION", 1)
	if hash != artifact.SHA256([]byte(afterFunction(stored))) {
		t.Fatal("server header normalization")
	}
	_, other, err := programSQL(u, []byte(source), strings.Repeat("b", 64))
	if other == hash || err != nil {
		t.Fatal("run markers do not affect the receipt")
	}
	if _, _, err := programSQL(u, []byte(source+" "), mark); err == nil {
		t.Fatal("source change after checking")
	}
	if _, _, err := programSQL(u, []byte(source), "*/"); err == nil {
		t.Fatal("invalid mark")
	}
	for _, text := range []string{
		strings.Replace(source, "CREATE FUNCTION", "CREATE OR REPLACE FUNCTION", 1),
		strings.Replace(source, `(i INT)`, `.f(i INT)`, 1),
		strings.Replace(source, `a""b`, "other", 1),
		strings.Replace(source, "CREATE FUNCTION", "CREATE PROCEDURE", 1),
		"ALTER FUNCTION f COMPILE",
	} {
		u.TargetSQLHash = artifact.SHA256([]byte(text))
		if _, _, err := programSQL(u, []byte(text), mark); err == nil {
			t.Fatal("wrong or replacing statement accepted")
		}
	}
}
