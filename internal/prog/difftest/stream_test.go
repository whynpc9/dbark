package difftest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"
)

// Feed result-set boundaries and read failures through database/sql itself.
type streamFixture struct {
	driver.Connector
	driver.Conn
	sets []streamSet
}

type streamSet struct {
	name string
	rows int
	err  error
}

func (s *streamFixture) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *streamFixture) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return s, nil
}
func (s *streamFixture) Close() error      { return nil }
func (s *streamFixture) Columns() []string { return []string{s.sets[0].name} }
func (s *streamFixture) Next(values []driver.Value) error {
	v := &s.sets[0]
	if v.rows == 0 {
		if v.err != nil {
			return v.err
		}
		return io.EOF
	}
	values[0] = int64(v.rows)
	v.rows--
	return nil
}
func (s *streamFixture) HasNextResultSet() bool { return len(s.sets) > 1 }
func (s *streamFixture) NextResultSet() error {
	if !s.HasNextResultSet() {
		return io.EOF
	}
	s.sets = s.sets[1:]
	return nil
}

func TestProcedureStream(t *testing.T) {
	decode := func(m *sql.ColumnType) (ResultColumn, error) {
		return ResultColumn{Column: column(m.Name(), "int", 4, 10, 0), Decode: func(v any) (any, error) { return v, nil }}, nil
	}
	projection := func(rows *sql.Rows) error {
		var n int64
		return rows.Scan(&n)
	}
	run := func(sets ...streamSet) (Effects, error) {
		db := sql.OpenDB(&streamFixture{sets: sets})
		defer db.Close()
		rows, err := db.QueryContext(t.Context(), "stream")
		if err != nil {
			t.Fatal(err)
		}
		e := Effects{}
		err = ReadProcedure(rows, "trailer", &e, decode, projection)
		return e, err
	}
	trailer := streamSet{name: "trailer", rows: 1}
	data := streamSet{name: "col", rows: 2}
	if e, err := run(data, streamSet{name: "empty"}, trailer); err != nil || len(e.Sets) != 2 || e.Sets[0].Ordered.Count != 2 || e.Sets[1].Ordered.Count != 0 {
		t.Fatal("lost a set", err)
	}
	interrupted := errors.New("interrupted")
	for name, sets := range map[string][]streamSet{
		"no trailer":            {data},
		"duplicate trailer":     {data, trailer, trailer},
		"missing projection":    {data, {name: "trailer"}},
		"extra projection":      {data, {name: "trailer", rows: 2}},
		"late data":             {trailer, data},
		"incomplete set":        {{name: "col", rows: 1, err: interrupted}},
		"incomplete projection": {{name: "trailer", rows: 1, err: interrupted}},
		"invalid column name":   {{name: "\xff", rows: 1}, trailer},
		"missing column name":   {{rows: 1}, trailer},
	} {
		if _, err := run(sets...); !errors.Is(err, ErrObservation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
