package twin

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/source"
)

// Exercise driver tokens that cannot be submitted as fixture DML. A
// valid-looking count must not hide a notice or an extra result set.
func checkTriggerStream(t *testing.T, lab *sql.DB) {
	ctx, cancel := context.WithTimeout(t.Context(), difftest.CallTimeout)
	defer cancel()
	c, err := lab.Conn(ctx)
	if err != nil {
		t.Fatal("twin connection")
	}
	defer c.Close()
	s := &Session{conn: c}
	const row = "SELECT CONVERT(bigint,2) AS measured"
	for _, test := range []struct {
		sql  string
		want error
	}{
		{"PRINT N'notice'; " + row, source.ErrWarning},
		{row + "; PRINT N'notice'", source.ErrWarning},
		{row + "; " + row, difftest.ErrDML},
		{"SELECT 1 AS alternate", difftest.ErrDML},
	} {
		if _, err := s.measuredDML(ctx, test.sql, "measured", nil); !errors.Is(err, test.want) {
			t.Error("unexpected response to incomplete stream", test.want)
		}
	}
	var messages sqlexp.ReturnMessage
	rows, err := c.QueryContext(ctx, row, &messages)
	if err != nil {
		t.Fatal("missing test stream")
	}
	defer rows.Close()
	interrupted, stop := context.WithCancel(ctx)
	stop()
	if _, err := readTriggerDML(interrupted, rows, &messages, "measured", func() error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal("interrupted stream was trusted")
	}
}

func TestTriggerMessages(t *testing.T) {
	key := sqlexp.MsgError{Error: mssql.Error{Number: 2627, Class: 14, State: 1}}
	end := sqlexp.MsgNotice{Message: mssql.Error{Number: 3621}}
	extra := sqlexp.MsgNotice{Message: mssql.Error{Number: 8153}}
	other := sqlexp.MsgError{Error: mssql.Error{Number: 515, Class: 16, State: 2}}
	result := sqlexp.MsgNext{}
	read := func(warning bool, stream ...sqlexp.RawMessage) error {
		var m triggerMessages
		for _, x := range stream {
			if err := m.accept(x); err != nil {
				return err
			}
		}
		return m.finish(warning)
	}
	var abort *triggerAbort
	if !errors.As(read(true, key, end), &abort) || abort.cause.Number != 2627 {
		t.Fatal("missing structured trigger error")
	}
	var e mssql.Error
	if !errors.As(read(false, key), &e) || e.Number != 2627 || read(false, result) != nil {
		t.Fatal("ordinary error or successful result changed")
	}
	type stream = []sqlexp.RawMessage
	for name, events := range map[string]stream{
		"alone": {end}, "reversed": {end, key}, "other error": {other, end},
		"another warning": {key, extra}, "extra warning": {key, end, extra},
		"repeat warning": {key, end, end}, "double error": {key, key, end},
		"another error": {key, end, other}, "result with error": {result, key, end},
		"trailing result": {key, end, result}, "wrong severity": {key, sqlexp.MsgNotice{Message: mssql.Error{Number: 3621, Class: 1}}},
		"wrong state":    {sqlexp.MsgError{Error: mssql.Error{Number: 2627, Class: 14, State: 2}}, end},
		"aggregate":      {sqlexp.MsgError{Error: mssql.Error{Number: 2627, Class: 14, State: 1, All: []mssql.Error{{Number: 2627}}}}, end},
		"untracked INFO": {key}, "warning after success": {result, extra},
	} {
		if err := read(true, events...); !errors.Is(err, source.ErrWarning) && !errors.Is(err, difftest.ErrDML) {
			t.Error("accepted", name)
		}
	}
	if !errors.Is(read(false, key, end), source.ErrWarning) || !errors.Is(read(false), difftest.ErrDML) ||
		!errors.Is(read(false, result, result), difftest.ErrDML) {
		t.Fatal("unconfirmed notice or invalid trailer accepted")
	}
}

func TestTriggerAbortRequiresRollbackAndEveryTable(t *testing.T) {
	a := &triggerAbort{cause: mssql.Error{Number: 2627, Class: 14, State: 1}}
	before := []difftest.Digest{{Hash: "host", Count: 2}, {Hash: "log", Count: 1}}
	e := &difftest.Effects{Before: before, After: slices.Clone(before), Durable: slices.Clone(before), Transaction: difftest.RolledBack, Affected: []int64{1}}
	if f := a.failure(e, 2); f == nil || f.Category != difftest.Constraint || f.Code != "2627" {
		t.Fatal("unclassified primary key conflict")
	}
	if a.failure(e, 1) != nil || a.failure(e, 0) != nil {
		t.Fatal("wrong observation scope")
	}
	for _, state := range []string{"", difftest.Open, difftest.Doomed, difftest.Committed} {
		e.Transaction = state
		if a.failure(e, 2) != nil {
			t.Error("unproved rollback", state)
		}
	}
	e.Transaction = difftest.RolledBack
	for _, phase := range [][]difftest.Digest{e.After, e.Durable} {
		for i := range phase {
			phase[i].Hash = "changed"
			if a.failure(e, 2) != nil {
				t.Error("partial or durable write")
			}
			phase[i] = before[i]
		}
	}
}
