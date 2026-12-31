package probe

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

// Only the current session and its database's public configuration are read.
// The observer looks up a single session ID and never fetches query text.
type session struct {
	id                                 int64
	version, mode, encoding, collation string
	encrypted, initialized             bool
}

func openSession(ctx context.Context, db *sql.DB, kind string) (*sql.Conn, session, error) {
	var s session
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, s, err
	}

	var query string
	if kind == source.SQLServer {
		_, err = conn.ExecContext(ctx, `SET NOCOUNT ON; SET XACT_ABORT ON; SET ANSI_WARNINGS ON;
			SET ARITHABORT ON; SET TEXTSIZE 2147483647; SET DATEFORMAT ymd;`)
		query = `SELECT @@SPID, CONVERT(varchar(64), SERVERPROPERTY('ProductVersion')),
			CONCAT('compatibility_level=', d.compatibility_level),
			CONCAT('codepage=', CONVERT(int, COLLATIONPROPERTY(d.collation_name, 'CodePage'))), d.collation_name,
			CAST(CASE WHEN c.encrypt_option = 'TRUE' THEN 1 ELSE 0 END AS bit),
			CAST(CASE WHEN @@TEXTSIZE = 2147483647 AND @@OPTIONS & 16968 = 16968
				AND s.date_format = 'ymd' THEN 1 ELSE 0 END AS bit)
			FROM sys.databases AS d CROSS JOIN sys.dm_exec_sessions AS s
			JOIN sys.dm_exec_connections AS c ON s.session_id = c.session_id
			WHERE d.database_id = DB_ID() AND s.session_id = @@SPID`
	} else {
		query = `SELECT pg_backend_pid(), current_setting('server_version_num'), 'postgresql',
			current_setting('server_encoding'),
			(SELECT datcollate FROM pg_catalog.pg_database WHERE datname = current_database()), ssl,
			current_setting('TimeZone') = 'UTC' AND current_setting('DateStyle') = 'ISO, YMD'
				AND current_setting('client_encoding') = 'UTF8' AND current_setting('search_path') = 'pg_catalog'
				AND current_setting('transaction_read_only') = 'on'
			FROM pg_catalog.pg_stat_ssl WHERE pid = pg_backend_pid()`
	}
	if err == nil {
		err = conn.QueryRowContext(ctx, query).Scan(&s.id, &s.version, &s.mode, &s.encoding, &s.collation,
			&s.encrypted, &s.initialized)
	}
	if err != nil {
		conn.Close()
		return nil, s, err
	}
	return conn, s, nil
}

func (s session) matches(other session) bool {
	s.id, other.id = 0, 0
	return s == other && s.initialized && s.encrypted
}

// interrupt observes both edges of a real server-side wait on a separate,
// pinned session. A client error alone, or an invisible request, proves nothing.
func interrupt(ctx context.Context, kind string, worker, observer *sql.Conn, id int64, timeout bool) (profile.State, string) {
	wait := "SELECT pg_catalog.pg_sleep(15)"
	active := "SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE pid = $1 AND state = 'active'"
	if kind == source.SQLServer {
		wait = "WAITFOR DELAY '00:00:15'"
		active = "SELECT count(*) FROM sys.dm_exec_requests WHERE session_id = @p1"
	}
	limit := 5 * time.Second
	if timeout {
		limit = 1500 * time.Millisecond
	}
	task, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := worker.ExecContext(task, wait)
		done <- err
	}()

	observe := func(expected bool) bool {
		check, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		for {
			var count int
			if err := observer.QueryRowContext(check, active, id).Scan(&count); err != nil {
				return false
			}
			if (count > 0) == expected {
				return true
			}
			select {
			case <-check.Done():
				return false
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	seen := observe(true) && task.Err() == nil
	if !timeout || !seen {
		cancel()
	}
	// Bound the wait below the duration of the synthetic server statement.
	timer := time.NewTimer(limit + 3*time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if !seen || ctx.Err() != nil {
			return profile.Unverified, "active request not independently observed"
		}
		want := context.Canceled
		if timeout {
			want = context.DeadlineExceeded
		}
		var state interface{ SQLState() string }
		cancelled := errors.Is(err, want) || (errors.As(err, &state) && state.SQLState() == "57014")
		if !cancelled || !errors.Is(task.Err(), want) {
			return profile.Unsupported, "client did not stop on the requested signal"
		}
	case <-timer.C:
		return profile.Unsupported, "client did not return before grace period"
	}
	if !observe(false) {
		return profile.Unsupported, "server termination not confirmed within grace period"
	}
	return profile.Supported, "active request observed, client interrupted, active request count returned to zero"
}
