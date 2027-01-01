package capture

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"math/big"
	"reflect"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/source"
)

var ErrGenerators = errors.New("generator freeze and per-sequence usage evidence required")

// Positions and continuations live only in the encrypted payload. The plan
// can be made while the application is still allocating numbers.
type Position struct {
	ID        string `json:"object_id"`
	Current   *int64 `json:"current,omitempty"`
	LastUsed  *int64 `json:"last_used,omitempty"`
	Called    bool   `json:"called"`
	Exhausted bool   `json:"exhausted"`
}

type Continuation struct {
	ID      string `json:"object_id"`
	Maximum *int64 `json:"column_high_water,omitempty"`
	Next    int64  `json:"next"`
}

// Catalog dependencies cannot reveal dynamic SQL or application-side range
// reservations. Require explicit evidence about consumers at freeze time.
func (f Freeze) coversGenerators(gens []plan.Entry) bool {
	if len(gens) > 0 && !f.GeneratorsFrozen {
		return false
	}
	n := 0
	for _, o := range gens {
		if o.Kind != "sequence" {
			continue
		}
		n++
		switch f.SequenceUsage[o.StableID] {
		case "catalog_defaults_only":
			if o.Counter.TableID == "" && len(o.Counter.Bindings) == 0 {
				return false
			}
		case "direct_calls_no_other_bindings":
		default:
			return false
		}
	}
	return n == len(f.SequenceUsage)
}

func (r *Reader) positions(ctx context.Context) ([]Position, error) {
	gens := r.Plan.Generators()
	if len(gens) == 0 {
		return nil, nil
	}
	c, err := r.pin(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	out := make([]Position, len(gens))
	for i, o := range gens {
		p := &out[i]
		p.ID = o.StableID
		if o.Counter.Rule == plan.PostgresContinuation {
			err = c.QueryRowContext(ctx, "SELECT last_value::bigint,is_called FROM "+o.PostgresName()).Scan(&p.Current, &p.Called)
			if err != nil {
				return nil, r.sourceError(ctx, err)
			}
			continue
		}
		query, check := source.CheckMessages(ctx)
		if o.Kind == "sequence" {
			err = c.QueryRowContext(query, `SELECT CONVERT(bigint,current_value),CONVERT(bigint,last_used_value),is_exhausted
				FROM sys.sequences WHERE object_id=OBJECT_ID(@name,'SO') AND HAS_PERMS_BY_NAME(@name,'OBJECT','VIEW DEFINITION')=1`,
				sql.Named("name", o.Qualified())).Scan(&p.Current, &p.LastUsed, &p.Exhausted)
		} else {
			// A never-used or truncated identity can have a pending DBCC
			// reseed. Its last_value is NULL, even when the first value has
			// changed. Read both fields in the same statement without allocating.
			err = c.QueryRowContext(query, `SELECT CONVERT(bigint,IDENT_CURRENT(@name)),CONVERT(bigint,last_value)
				FROM sys.identity_columns
				WHERE object_id=OBJECT_ID(@name,'U') AND column_id=@ordinal`,
				sql.Named("name", o.Qualified()), sql.Named("ordinal", o.Counter.Column)).Scan(&p.Current, &p.LastUsed)
		}
		if err != nil {
			return nil, r.sourceError(ctx, err)
		}
		if err = check(); err != nil {
			return nil, err
		}
		p.Called = p.LastUsed != nil
	}
	return out, nil
}

func (r *Reader) CheckGenerators(ctx context.Context) error {
	if r.offline() {
		return ctx.Err()
	}
	got, err := r.positions(ctx)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, r.Epoch.Positions) {
		return r.invalidate(artifact.ErrInvalid)
	}
	return nil
}

// SQL Server current_value includes the last reservation made by
// sp_sequence_get_range. Before the first call it equals start_value.
// Validate before adding one, including at the signed BIGINT boundary.
func continuation(c plan.Counter, p Position, high *int64) (int64, bool) {
	if c.Rule == plan.PostgresContinuation {
		return postgresContinuation(c, p, high)
	}
	if c.Cycle || c.Cached || c.Increment != 1 || c.Minimum > c.Start || c.Start > c.Maximum ||
		p.Current == nil || p.Exhausted || p.Called != (p.LastUsed != nil) {
		return 0, false
	}
	next := *p.Current
	advance := p.Called
	switch c.Kind {
	case "identity":
		// IDENT_CURRENT is the first value when last_value is NULL and
		// the previous value after a call (including DELETE then RESEED).
		if p.LastUsed != nil && *p.LastUsed != next {
			return 0, false
		}
	case "sequence":
		if next < c.Minimum || next > c.Maximum ||
			p.LastUsed != nil && (*p.LastUsed < c.Minimum || *p.LastUsed > next) {
			return 0, false
		}
		advance = advance || next != c.Start
	default:
		return 0, false
	}
	if advance {
		if next >= c.Maximum {
			return 0, false
		}
		next++
	}
	if c.Kind == "sequence" {
		next = max(c.Start, next)
	}
	if next < c.Minimum || next > c.Maximum {
		return 0, false
	}
	if high != nil {
		if *high >= c.Maximum {
			return 0, false
		}
		next = max(next, *high+1)
	}
	return next, true
}

// A cached PostgreSQL sequence stores the last reservation. is_called=false
// makes last_value itself eligible, including after a manual restart.
// Stay on the same progression while skipping the combined high water.
// The distance between signed endpoints can exceed MaxInt64.
func postgresContinuation(c plan.Counter, p Position, high *int64) (int64, bool) {
	if c.Kind != "sequence" || c.Increment <= 0 || c.Cycle || c.CacheSize < 1 || c.Cached != (c.CacheSize > 1) ||
		p.Current == nil || p.Exhausted || p.LastUsed != nil || *p.Current < c.Minimum || *p.Current > c.Maximum || c.Start < c.Minimum || c.Start > c.Maximum {
		return 0, false
	}
	next, step := big.NewInt(*p.Current), big.NewInt(c.Increment)
	if p.Called {
		next.Add(next, step)
	}
	if high != nil && next.Cmp(big.NewInt(*high)) <= 0 {
		n := new(big.Int).Sub(big.NewInt(*high), next)
		n.Quo(n, step)
		n.Add(n, big.NewInt(1))
		next.Add(next, n.Mul(n, step))
	}
	if !next.IsInt64() || next.Int64() > c.Maximum {
		return 0, false
	}
	v := next.Int64()
	for _, b := range c.Bindings {
		switch b.Type {
		case "int":
			if v < math.MinInt32 || v > math.MaxInt32 {
				return 0, false
			}
		case "smallint":
			if v < math.MinInt16 || v > math.MaxInt16 {
				return 0, false
			}
		case "bigint":
		default:
			return 0, false
		}
	}
	return v, true
}

func generatorColumns(c *plan.Counter) []plan.CounterBinding {
	if c.TableID != "" {
		return []plan.CounterBinding{{TableID: c.TableID, Column: c.Column}}
	}
	return c.Bindings
}

type boundColumn struct{ index, field int }

func (m *Manifest) bindGenerators(gens, tables []plan.Entry) map[string][]boundColumn {
	if len(gens) == 0 {
		return nil
	}
	byID := make(map[string]plan.Entry, len(tables))
	for _, t := range tables {
		byID[t.StableID] = t
	}
	columns := map[string][]boundColumn{}
	for i, o := range gens {
		m.Generators = append(m.Generators, Continuation{ID: o.StableID})
		for _, b := range generatorColumns(o.Counter) {
			for j, col := range byID[b.TableID].Columns {
				if col.Ordinal == b.Column {
					columns[b.TableID] = append(columns[b.TableID], boundColumn{i, j})
				}
			}
		}
	}
	return columns
}

func (c *Continuation) observe(v any) error {
	if v == nil {
		return nil
	}
	n, ok := v.(int64)
	if !ok {
		return ErrValue
	}
	if c.Maximum == nil {
		c.Maximum = &n
	} else if n > *c.Maximum {
		*c.Maximum = n
	}
	return nil
}

func (m Manifest) validateGenerators(p plan.Plan) error {
	gens := p.Generators()
	if len(m.Generators) != len(gens) || len(m.Epoch.Positions) != len(gens) || !m.Epoch.Evidence.coversGenerators(gens) {
		return artifact.ErrInvalid
	}
	if len(gens) == 0 {
		return nil
	}
	byID := make(map[string]Table, len(m.Tables))
	for _, t := range m.Tables {
		byID[t.ID] = t
	}
	for i, o := range gens {
		b, pos := m.Generators[i], m.Epoch.Positions[i]
		c := o.Counter
		nonNull := false
		for _, col := range generatorColumns(c) {
			t := byID[col.TableID]
			j := slices.IndexFunc(t.Preflight, func(d Domain) bool { return d.Column == col.Column })
			if j < 0 {
				return artifact.ErrInvalid
			}
			nonNull = nonNull || t.Preflight[j].NonNull > 0
		}
		if nonNull != (b.Maximum != nil) {
			return artifact.ErrInvalid
		}
		want, ok := continuation(*c, pos, b.Maximum)
		if !ok || b.ID != o.StableID || pos.ID != b.ID || b.Next != want {
			return artifact.ErrInvalid
		}
	}
	return nil
}

// CreateTable uses exactly the same sealed seed on creation, recovery and
// both independent catalog reads. The plan itself contains no live keys.
func (m Manifest) CreateTable(p plan.Plan, o plan.Entry) (string, error) {
	if o.Counter == nil {
		return p.CreateTable(o)
	}
	for _, g := range m.Generators {
		if g.ID == o.StableID {
			return p.CreateSeededTable(o, g.Next)
		}
	}
	return "", artifact.ErrInvalid
}
