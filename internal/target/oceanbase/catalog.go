//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/structure"
)

type physical struct{ OID, Data int64 }

type relation struct {
	physical
	Kind       string
	Definition string
	Indexes    map[string]physical
	Foreign    map[string]string
}

type schema map[string]relation

// A deferred ALTER may add only the separately journaled foreign key.
// Bind the base proof to both the object number and the tablet number:
// TRUNCATE on this build retains OBJECT_ID and changes DATA_OBJECT_ID.
func (r relation) base() string {
	r.Foreign = nil
	h, _ := artifact.Hash(r)
	return h
}

func (s schema) controls() string {
	c := schema{}
	for _, d := range controls {
		r, ok := s[d.name]
		if !ok || r.Kind != "TABLE" || len(r.Indexes) != 0 || len(r.Foreign) != 0 {
			return ""
		}
		c[d.name] = r
	}
	h, _ := artifact.Hash(c)
	return h
}

func each(ctx context.Context, q reader, stmt string, visit func(*sql.Rows) error, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

func quote(s string) string { return structure.Quote(s) }

// The only allowed catalog expansion after preparation is an explicitly
// named foreign key. Keep the rest of SHOW CREATE, including defaults,
// checks, generated expressions, table options, index order and collation.
func (r *relation) read(ctx context.Context, q reader, name string) error {
	var got, stmt string
	if r.Kind == "VIEW" {
		var charset, collation string
		err := q.QueryRowContext(ctx, "SHOW CREATE VIEW "+quote(name)).Scan(&got, &stmt, &charset, &collation)
		if err != nil || got != name || charset != "utf8mb4" || collation != "utf8mb4_bin" {
			return errors.Join(artifact.ErrInvalid, err)
		}
		r.Definition = stmt
		return nil
	}
	if err := q.QueryRowContext(ctx, "SHOW CREATE TABLE "+quote(name)).Scan(&got, &stmt); err != nil {
		return err
	}
	if got != name || !strings.Contains(stmt, "DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_bin ") {
		return artifact.ErrInvalid
	}
	lines := strings.Split(stmt, "\n")
	if len(lines) < 3 {
		return artifact.ErrInvalid
	}
	var base []string
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimSuffix(line, ","))
		if rest, ok := strings.CutPrefix(line, `CONSTRAINT "`); ok {
			key, _, fk := strings.Cut(rest, `" FOREIGN KEY (`)
			if fk {
				if r.Foreign == nil {
					r.Foreign = map[string]string{}
				}
				if r.Foreign[key] != "" {
					return artifact.ErrInvalid
				}
				r.Foreign[key] = line
				continue
			}
		}
		base = append(base, line)
	}
	r.Definition = strings.Join(base, "\n")
	return nil
}

func (m *migration) catalog(ctx context.Context, q reader) (schema, error) {
	// MySQL-mode sequences do not appear in DBA_OBJECTS. Check those
	// separately, as well as potentially hidden application code.
	var extra, tables int
	err := q.QueryRowContext(ctx, strong+`(SELECT COUNT(*) FROM oceanbase.DBA_SEQUENCES WHERE SEQUENCE_OWNER=DATABASE())
		+(SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema=DATABASE())
		+(SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema=DATABASE())
		+(SELECT COUNT(*) FROM information_schema.events WHERE event_schema=DATABASE())
		+(SELECT COUNT(*) FROM information_schema.table_constraints WHERE table_schema=DATABASE() AND enforced<>'YES'),
		(SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE())`).Scan(&extra, &tables)
	if err != nil || extra != 0 {
		return nil, errors.Join(load.ErrConflict, err)
	}
	s := schema{}
	indexes := map[string]physical{}
	err = each(ctx, q, strong+`OBJECT_NAME,OBJECT_TYPE,OBJECT_ID,COALESCE(DATA_OBJECT_ID,0),STATUS,TEMPORARY
		FROM oceanbase.DBA_OBJECTS WHERE OWNER=DATABASE() AND OBJECT_TYPE<>'DATABASE'`, func(rows *sql.Rows) error {
		var name, status, temp string
		var r relation
		if err := rows.Scan(&name, &r.Kind, &r.OID, &r.Data, &status, &temp); err != nil {
			return err
		}
		if status != "VALID" || temp != "N" || r.OID <= 0 || r.Kind != "VIEW" && r.Data <= 0 {
			return load.ErrConflict
		}
		switch r.Kind {
		case "TABLE", "VIEW":
			if _, ok := s[name]; ok {
				return load.ErrConflict
			}
			s[name] = r
		case "INDEX":
			if _, ok := indexes[name]; ok {
				return load.ErrConflict
			}
			indexes[name] = r.physical
		default:
			return load.ErrConflict
		}
		return nil
	})
	if err != nil || len(s) != tables {
		return nil, errors.Join(load.ErrConflict, err)
	}
	if len(indexes) > 0 {
		err = each(ctx, q, strong+`DISTINCT table_name,index_name FROM information_schema.statistics WHERE table_schema=DATABASE() AND index_name<>'PRIMARY'`, func(rows *sql.Rows) error {
			var table, index string
			if err := rows.Scan(&table, &index); err != nil {
				return err
			}
			r := s[table]
			if r.Kind != "TABLE" || indexes[index].OID == 0 {
				return load.ErrConflict
			}
			if r.Indexes == nil {
				r.Indexes = map[string]physical{}
			}
			r.Indexes[index] = indexes[index]
			delete(indexes, index)
			s[table] = r
			return nil
		})
		if err != nil || len(indexes) != 0 {
			return nil, errors.Join(load.ErrConflict, err)
		}
	}
	for name, r := range s {
		if err := r.read(ctx, q, name); err != nil {
			return nil, err
		}
		s[name] = r
	}
	return s, nil
}
