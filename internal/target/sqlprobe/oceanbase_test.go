//go:build oceanbase

package sqlprobe

import (
	"crypto/tls"
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestMySQLLockAndOptions(t *testing.T) {
	testkit.CheckArchive(t, OceanBaseDriver)
	e, err := parse("oceanbase://dbark_probe%40tenant:p@127.0.0.1:2881/dbark_probe", "oceanbase", "")
	if err != nil {
		t.Fatal(err)
	}
	o := oceanbase{e}
	cfg := o.config(e.address, sandbox)
	if cfg.Net != "tcp" || cfg.Addr != e.address || cfg.DBName != sandbox || cfg.User != "dbark_probe@tenant" ||
		cfg.TLS == nil || cfg.TLS.MinVersion < tls.VersionTLS12 || cfg.TLS.InsecureSkipVerify || cfg.AllowFallbackToPlaintext ||
		cfg.AllowAllFiles || cfg.AllowCleartextPasswords || cfg.AllowOldPasswords || cfg.ClientFoundRows || cfg.ParseTime ||
		cfg.InterpolateParams || cfg.MultiStatements || !cfg.RejectReadOnly || cfg.ReadTimeout == 0 || cfg.WriteTimeout == 0 ||
		cfg.Timeout == 0 || cfg.MaxAllowedPacket != 0 || len(cfg.Params) != 0 || !cfg.CheckConnLiveness {
		t.Fatal("unexpected locked MySQL options")
	}
	if !o.unique(&mysql.MySQLError{Number: 1062}) || !o.deadlock(&mysql.MySQLError{Number: 1213}) ||
		o.unique(errors.New("1062")) || o.deadlock(&mysql.MySQLError{Number: 1205}) {
		t.Fatal("duplicate and deadlock require typed server errors")
	}
}
