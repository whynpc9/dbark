//go:build kingbasees

package kingbase

import (
	"errors"
	"testing"

	"github.com/whynpc9/dbark/internal/target"
)

func TestEndpointBindsSingleServerAndNamespace(t *testing.T) {
	const namespace = "migration_target"
	const good = "kingbase://migration_target:p%27%5C%40@server.local:54321/sales"
	e, err := parse(good, namespace, "")
	if err != nil || e.address != "server.local:54321" || e.database != "sales" || e.user != namespace || e.password != "p'\\@" {
		t.Fatal("failed to bind explicit endpoint")
	}
	for _, bad := range []string{
		"postgresql://migration_target:p@server.local:54321/sales",
		"kingbase://migration_target:p@server.local/sales",
		"kingbase://migration_target:p@host1,host2:54321/sales",
		"kingbase://migration_target:p@server.local:0/sales",
		"kingbase://migration_target:p@server.local:54321/sales/test",
		"kingbase://migration_target:p@server.local:54321/sales%2Ftest",
		"kingbase://migration_target:p@server.local:54321/",
		"kingbase://migration_target@server.local:54321/sales",
		"kingbase://other:p@server.local:54321/sales",
		"kingbase://server.local:54321/sales",
		good + "?sslmode=disable", good + "?options=x", good + "#host",
	} {
		if _, err := parse(bad, namespace, ""); !errors.Is(err, target.ErrDSN) {
			t.Fatal("accepted an invalid endpoint")
		}
	}
	if _, err := parse(good, namespace, t.TempDir()+"/missing.pem"); !errors.Is(err, target.ErrDSN) {
		t.Fatal("accepted a missing CA")
	}
}
