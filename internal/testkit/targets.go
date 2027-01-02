//go:build kingbasees || oceanbase

package testkit

import (
	"context"
	"crypto/rand"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SQLTarget creates a new server. No administrator credentials or remote
// endpoint can be supplied by the caller. Only the client inside this
// disposable container may bootstrap the test account and server TLS.
type SQLTarget struct {
	Database
	probe, sys string
	programs   [2]string // sandbox and business passwords
	standby    bool
}

func StartSQLTarget(t testing.TB, kind string) SQLTarget {
	t.Helper()
	return startSQLTarget(t, kind, "pg", false)
}

// StartKingbaseMode initializes a cluster in another compatibility mode.
func StartKingbaseMode(t testing.TB, mode string) SQLTarget {
	t.Helper()
	return startSQLTarget(t, "kingbasees", mode, false)
}

func startSQLTarget(t testing.TB, kind, mode string, standbyPort bool) SQLTarget {
	t.Helper()
	tag := "KINGBASEES"
	if kind == "oceanbase_mysql" {
		tag = "OCEANBASE"
	}
	if os.Getenv("DBARK_"+tag+"_INTEGRATION") != "1" {
		t.Skip("requires an authorized local database fixture")
	}
	ca, env := fixtureTLS(t)
	d := SQLTarget{Database: Database{Kind: kind, CAFile: ca, Password: "Db2" + rand.Text()}, probe: "Db3" + rand.Text(), sys: "Db4" + rand.Text(),
		programs: [2]string{"Db5" + rand.Text(), "Db6" + rand.Text()}}
	var args []string
	var port string
	switch kind {
	case "kingbasees":
		port = "54321"
		home := os.Getenv("DBARK_TEST_KINGBASE_SERVER")
		if !filepath.IsAbs(home) || strings.Contains(home, ",") {
			t.Fatal("DBARK_TEST_KINGBASE_SERVER must be an absolute path to the licensed Server directory")
		}
		for _, name := range []string{"initdb", "ksql", "kingbase", "license.dat"} {
			if _, err := os.Stat(filepath.Join(home, "bin", name)); err != nil {
				t.Fatal("incomplete KingbaseES Server directory")
			}
		}
		env = append(env, "KES_PASS="+d.Password, "KES_MODE="+mode)
		args = []string{"--user=postgres", "--entrypoint=/bin/sh", "--env", "KES_PASS", "--env", "KES_MODE", "--env", "DBARK_CERT", "--env", "DBARK_KEY",
			"--mount", "type=bind,source=" + home + ",target=/opt/kes,readonly", "postgres:17.6", "-c", startKingbase}
	case "oceanbase_mysql":
		port = "2881"
		env = append(env, "OB_TENANT_PASSWORD="+d.Password, "OB_SYS_PASSWORD="+d.sys)
		args = []string{"--env", "OB_TENANT_PASSWORD", "--env", "OB_SYS_PASSWORD", "--env", "OB_TENANT_NAME=dbark_t", "--env", "MODE=MINI",
			"quay.io/oceanbase/oceanbase-ce:4.3.5.6-106000012026040916"}
	default:
		t.Fatal("unknown target")
	}
	if standbyPort {
		args = append([]string{"--publish", "127.0.0.1::54322"}, args...)
	}
	id, err := docker(t.Context(), time.Minute, env, "", append([]string{"run", "--pull=never", "--detach", "--rm", "--publish", "127.0.0.1::" + port}, args...)...)
	if err != nil {
		t.Fatalf("could not start %s, check local images and test resources", kind)
	}
	d.id = id
	t.Cleanup(func() {
		if _, err := docker(context.Background(), 30*time.Second, nil, "", "rm", "-f", "-v", id); err != nil {
			t.Errorf("remove %s: %v", kind, err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	wait := func(ready func() bool) {
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatalf("%s fixture failed to become ready", kind)
			case <-time.After(time.Second):
			}
		}
	}
	wait(func() bool {
		addr, err := docker(ctx, 10*time.Second, nil, "", "port", id, port+"/tcp")
		if err != nil {
			return false
		}
		a, err := netip.ParseAddrPort(addr)
		if err != nil || a.Addr() != netip.MustParseAddr("127.0.0.1") || a.Port() == 0 {
			t.Fatal("expected loopback port")
		}
		d.Address = addr
		out, err := d.admin(ctx, "SELECT 1;")
		return err == nil && out == "1"
	})
	if kind == "kingbasees" {
		d.Admin(t, `CREATE DATABASE dbark_probe;
\connect dbark_probe
CREATE USER dbark_probe PASSWORD '`+d.probe+`';
CREATE SCHEMA dbark_probe AUTHORIZATION dbark_probe;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;`)
		return d
	}
	// Scope the server-wide setting to this newly created disposable
	// container. The probe has no permission to alter it.
	root, err := os.ReadFile(ca)
	if err != nil {
		t.Fatal(err)
	}
	env = append(env, "DBARK_CA="+string(root))
	if _, err = docker(ctx, 15*time.Second, env, "", "exec", "--env", "DBARK_CERT", "--env", "DBARK_KEY", "--env", "DBARK_CA", id, "sh", "-c", installOBWallet); err != nil {
		t.Fatal("cannot provision test wallet")
	}
	if _, err = docker(ctx, 15*time.Second, []string{"MYSQL_PWD=" + d.sys}, "ALTER SYSTEM SET ssl_client_authentication=true;\n", "exec", "-i", "--env", "MYSQL_PWD", id,
		"obclient", "-h127.0.0.1", "-P2881", "-uroot@sys", "-ANB"); err != nil {
		t.Fatal("cannot start TLS on test observer")
	}
	wait(func() bool {
		out, err := docker(ctx, 15*time.Second, []string{"MYSQL_PWD=" + d.Password}, "", "exec", "--env", "MYSQL_PWD", id,
			"obclient", "--ssl", "-h127.0.0.1", "-P2881", "-uroot@dbark_t", "-ANB", "-e", "status")
		return err == nil && strings.Contains(out, "Cipher in use")
	})
	d.Admin(t, `CREATE DATABASE dbark_probe CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
CREATE USER 'dbark_probe'@'%' IDENTIFIED BY '`+d.probe+`';
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP ON dbark_probe.* TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OBJECTS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OB_TENANTS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OB_TABLE_LOCATIONS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.GV$OB_LOCKS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.GV$OB_TRANSACTION_SCHEDULERS TO 'dbark_probe'@'%';`)
	return d
}

func (d SQLTarget) URL() string {
	scheme, user := "kingbase", "dbark_probe"
	if d.Kind == "oceanbase_mysql" {
		scheme, user = "oceanbase", "dbark_probe@dbark_t"
	}
	u := url.URL{Scheme: scheme, Host: d.Address, Path: "/dbark_probe", User: url.UserPassword(user, d.probe)}
	return u.String()
}

// PreparePrograms does what an administrator must do once before the program
// checks: a sandbox account, a stand-in for business data, and grants that
// keep every other namespace closed.
func (d SQLTarget) PreparePrograms(t testing.TB) {
	t.Helper()
	if d.Kind == "kingbasees" {
		d.Admin(t, `\connect dbark_probe
REVOKE CREATE ON SCHEMA sysaudit FROM PUBLIC;
CREATE USER dbark_sandbox PASSWORD '`+d.programs[0]+`';
CREATE SCHEMA dbark_sandbox AUTHORIZATION dbark_sandbox;
CREATE USER dbark_business PASSWORD '`+d.programs[1]+`';
CREATE SCHEMA dbark_business AUTHORIZATION dbark_business;
CREATE TABLE dbark_business.dbark_witness (id int PRIMARY KEY, v int);
INSERT INTO dbark_business.dbark_witness VALUES (1,1);
ALTER TABLE dbark_business.dbark_witness OWNER TO dbark_business;`)
		return
	}
	d.Admin(t, `GRANT ALTER ON dbark_probe.* TO 'dbark_probe'@'%';
CREATE DATABASE dbark_sandbox CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
CREATE USER 'dbark_sandbox'@'%' IDENTIFIED BY '`+d.programs[0]+`';
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP,ALTER,INDEX,CREATE VIEW,CREATE ROUTINE,ALTER ROUTINE,EXECUTE,TRIGGER ON dbark_sandbox.* TO 'dbark_sandbox'@'%';
CREATE DATABASE dbark_business CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
CREATE USER 'dbark_business'@'%' IDENTIFIED BY '`+d.programs[1]+`';
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP,ALTER ON dbark_business.* TO 'dbark_business'@'%';
CREATE TABLE dbark_business.dbark_witness (id INT PRIMARY KEY, v INT);
INSERT INTO dbark_business.dbark_witness VALUES (1,1);`)
}

func (d SQLTarget) ProgramURLs() (sandbox, business string) {
	u, _ := url.Parse(d.URL())
	make := func(name, password string) string {
		v := *u
		user := name
		if d.Kind == "oceanbase_mysql" {
			v.Path, user = "/"+name, name+"@dbark_t"
		}
		v.User = url.UserPassword(user, password)
		return v.String()
	}
	return make("dbark_sandbox", d.programs[0]), make("dbark_business", d.programs[1])
}

func (d SQLTarget) Admin(t testing.TB, query string) string {
	t.Helper()
	out, err := d.admin(t.Context(), query)
	if err != nil {
		t.Fatalf("%s native fixture SQL failed", d.Kind)
	}
	return out
}

func (d SQLTarget) admin(ctx context.Context, query string) (string, error) {
	if d.Kind == "kingbasees" {
		port := "54321"
		if d.standby {
			port = "54322"
		}
		return docker(ctx, 15*time.Second, nil, query+"\n", "exec", "-i", "--env", "LD_LIBRARY_PATH=/tmp/kes/lib", "-w", "/tmp", d.id,
			"/tmp/kes/bin/ksql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-U", "system", "-d", "test", "-p", port)
	}
	return docker(ctx, 15*time.Second, []string{"MYSQL_PWD=" + d.Password}, query+"\n", "exec", "-i", "--env", "MYSQL_PWD", d.id,
		"obclient", "-h127.0.0.1", "-P2881", "-uroot@dbark_t", "-ANB")
}

// Use only the Linux user and runtime libraries of the base image. The
// mounted installation is read-only. KES writes its license state to the
// private container copy and initializes an independent PG-mode cluster.
const startKingbase = installCertificate + `
cp -R /opt/kes /tmp/kes
export PATH=/tmp/kes/bin:$PATH LD_LIBRARY_PATH=/tmp/kes/lib
umask 077
mkdir /tmp/kb
cd /tmp/kb
printf '%s\n' "$KES_PASS" > pw
unset KES_PASS
initdb -D /tmp/kb/data -U system --dbmode="$KES_MODE" --locale=C -E UTF8 --pwfile=pw --auth-host=scram-sha-256 --auth-local=trust >/dev/null
rm pw
echo "hostssl all all 0.0.0.0/0 scram-sha-256" >>data/sys_hba.conf
exec kingbase -D /tmp/kb/data -h '*' -p 54321 -c ssl=on -c ssl_cert_file=/tmp/server.pem -c ssl_key_file=/tmp/server.key -c ssl_min_protocol_version=TLSv1.2
`

const installOBWallet = `
set -eu
umask 077
cd /root/ob/observer
mkdir -p wallet
printf '%s' "$DBARK_CA" > wallet/ca.pem
printf '%s' "$DBARK_CERT" > wallet/server-cert.pem
printf '%s' "$DBARK_KEY" > wallet/server-key.pem
`
