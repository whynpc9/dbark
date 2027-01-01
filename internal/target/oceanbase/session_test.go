//go:build oceanbase

package oceanbase

import (
	"crypto/tls"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/obdriver"
)

func TestPinnedEndpoint(t *testing.T) {
	const dsn = "oceanbase://sales%40tenant1:a%3Ab%40c@db.example:2881/sales"
	e, err := parse(dsn, "sales", "root.pem")
	if err != nil || e.server != "db.example" || e.address != "db.example:2881" || e.namespace != "sales" || e.tenant != "tenant1" || e.password != "a:b@c" || e.caFile != "root.pem" {
		t.Fatal("valid direct endpoint refused", err)
	}
	for _, invalid := range []string{
		"oceanbase://db.example:2881/sales", "oceanbase://sales%40tenant1@db.example:2881/sales",
		strings.Replace(dsn, "sales%40", "root%40", 1), strings.Replace(dsn, "tenant1", "Sys", 1),
		strings.Replace(dsn, "tenant1", "tenant%23cluster", 1), strings.Replace(dsn, "2881", "0", 1),
		strings.Replace(dsn, "db.example", "one,two", 1), strings.Replace(dsn, "/sales", "/else", 1),
		strings.Replace(dsn, "oceanbase:", "mysql:", 1), dsn + "?", dsn + "?tls=false", dsn + "?allowAllFiles=true", dsn + "#",
	} {
		if _, err := parse(invalid, "sales", ""); !errors.Is(err, target.ErrDSN) {
			t.Fatal("accepted unbound endpoint")
		}
	}
	tc := &tls.Config{ServerName: e.server}
	c := obdriver.Config(e.address, "sales@tenant1", e.password, e.namespace, tc)
	if c.TLS == tc || c.TLS.ServerName != e.server || c.TLS.InsecureSkipVerify || c.AllowAllFiles || c.AllowFallbackToPlaintext || c.AllowCleartextPasswords ||
		c.MultiStatements || c.InterpolateParams || c.ClientFoundRows || c.ParseTime || !c.RejectReadOnly {
		t.Fatal("wire configuration no longer matches the probe")
	}
}

func TestGuardScope(t *testing.T) {
	names := map[string]bool{}
	for _, tenant := range []int64{1001, 1002} {
		for _, namespace := range []string{strings.Repeat("n", 64), strings.Repeat("n", 63) + "o"} {
			for _, purpose := range []int{0, 1} {
				key := obdriver.Guard(tenant, namespace, purpose)
				if len(key) > 64 || names[key] || key != obdriver.Guard(tenant, namespace, purpose) {
					t.Fatal("unstable, oversized or shared lock name")
				}
				names[key] = true
			}
		}
	}
}

func TestWireValues(t *testing.T) {
	bit := catalog.Column{Type: "bit"}
	for _, b := range []string{"", "2", "-1", "true", "01"} {
		if _, err := decode(bit, []byte(b)); err == nil {
			t.Fatalf("accepted invalid boolean %q", b)
		}
	}
	for b, want := range map[string]bool{"0": false, "1": true} {
		if v, err := decode(bit, []byte(b)); err != nil || v != want {
			t.Fatal("boolean", err)
		}
	}
	bin := catalog.Column{Type: "varbinary", MaxBytes: 20}
	if v, err := decode(bin, nil); err != nil || v != nil {
		t.Fatal("lost NULL", err)
	}
	if v, err := decode(bin, []byte{}); err != nil || v.([]byte) == nil || len(v.([]byte)) != 0 {
		t.Fatal("lost empty binary", err)
	}
	col := catalog.Column{Type: "datetimeoffset", Scale: 7}
	const iso = "2027-01-01T11:22:33.1234567-03:30"
	v, err := decode(col, []byte(iso))
	if err != nil || bind(col, v) != iso || v.(time.Time).Nanosecond() != 123456700 {
		t.Fatal("changed 100 ns ticks or offset", err)
	}
	for _, bad := range []string{iso[:27], iso[:26] + iso[27:], iso[:27] + "Z", iso[:27] + "-00:00"} {
		if _, err := decode(col, []byte(bad)); err == nil {
			t.Fatalf("accepted noncanonical timestamp %q", bad)
		}
	}
}
