package testkit

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Database is a disposable fixture. Native queries use the client within the
// container, so assertions do not depend on dbark's driver's decoding.
type Database struct {
	Kind     string
	Address  string
	CAFile   string
	Password string
	id       string
}

func StartDatabase(t testing.TB, kind string) Database {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("run make integration to start disposable databases")
	}
	db := Database{Kind: kind, Password: "Dbark-1!" + rand.Text()}
	var image, port, start string
	ca, env := fixtureTLS(t)
	db.CAFile = ca
	switch kind {
	case "postgresql":
		image = os.Getenv("DBARK_TEST_POSTGRES_IMAGE")
		if image == "" {
			image = "postgres:17.6"
		}
		port = "5432"
		start = startPostgres
		env = append(env, "POSTGRES_PASSWORD="+db.Password)
	case "sqlserver":
		image = os.Getenv("DBARK_TEST_MSSQL_IMAGE")
		if image == "" {
			image = "mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04"
		}
		port = "1433"
		start = startSQLServer
		env = append(env, "ACCEPT_EULA=Y", "MSSQL_PID=Developer", "MSSQL_SA_PASSWORD="+db.Password)
	default:
		t.Fatal("unknown database fixture")
	}
	args := []string{"run", "--detach", "--rm", "--hostname", "dbark-fixture", "--entrypoint", "/bin/sh", "--publish", "127.0.0.1::" + port}
	for _, pair := range env {
		key, _, _ := strings.Cut(pair, "=")
		args = append(args, "--env", key)
	}
	id, err := docker(t.Context(), 5*time.Minute, env, "", append(args, image, "-c", start)...)
	if err != nil {
		t.Fatalf("start %s: %v", kind, err)
	}
	db.id = id
	t.Cleanup(func() {
		if _, err := docker(context.Background(), 30*time.Second, nil, "", "rm", "-f", "-v", id); err != nil {
			t.Errorf("remove %s fixture %s: %v", kind, id, err)
		}
	})
	// Docker Desktop may report the container as running before publishing
	// its ephemeral port. Both SQL and the binding must be ready.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for {
		got, err := db.query(ctx, "SELECT 1;")
		if err == nil && got == "1" {
			db.Address, err = docker(ctx, 10*time.Second, nil, "", "port", id, port+"/tcp")
			if err == nil {
				addr, parseErr := netip.ParseAddrPort(db.Address)
				if parseErr != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
					t.Fatalf("invalid loopback port for %s", kind)
				}
				return db
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s readiness failed: %v", kind, err)
		case <-time.After(time.Second):
		}
	}
}

func (db Database) DSN(user, password string) string {
	u := url.URL{Scheme: db.Kind, Host: db.Address, User: url.UserPassword(user, password)}
	if db.Kind == "postgresql" {
		u.Path = "/postgres"
	} else {
		u.RawQuery = "database=master"
	}
	return u.String()
}

func (db Database) SQL(t testing.TB, sql string) string {
	t.Helper()
	out, err := db.query(t.Context(), sql)
	if err != nil {
		t.Fatalf("%s native SQL: %v", db.Kind, err)
	}
	return out
}

func (db Database) query(ctx context.Context, sql string) (string, error) {
	if db.Kind == "postgresql" {
		// TCP avoids observing the temporary, socket-only initialization server.
		return docker(ctx, 15*time.Second, []string{"PGPASSWORD=" + db.Password}, sql+"\n",
			"exec", "-i", "--env", "PGPASSWORD", db.id, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-h", "127.0.0.1")
	}
	return docker(ctx, 15*time.Second, []string{"SQLCMDPASSWORD=" + db.Password}, "SET NOCOUNT ON;\n"+sql+"\nGO\n",
		"exec", "-i", "--env", "SQLCMDPASSWORD", db.id, "/opt/mssql-tools18/bin/sqlcmd", "-S", "localhost",
		"-U", "sa", "-C", "-b", "-h", "-1", "-W", "-l", "3")
}

func docker(parent context.Context, timeout time.Duration, env []string, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("%w: %s", err, e.Stderr)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
