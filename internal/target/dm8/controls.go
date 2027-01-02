//go:build dm8

package dm8

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
)

// Preserve the v1 binding's field and sort order.
type controlColumn struct {
	Table, Name, Type, Nullable            string
	Default                                sql.NullString
	PhysicalID                             int64
	Ordinal, Length, Precision, Scale, Key int
}

// Compare each definition with the catalog, including column order, exact
// widths and defaults, and immediate, enabled primary keys. This applies
// before the very first write into a new control table as well as on resume.
func (m *migration) controlColumns(ctx context.Context, name, ddl string, physical int64) ([]controlColumn, error) {
	rows, err := m.control.QueryContext(ctx, `SELECT O.OBJECT_NAME,O.OBJECT_ID,T.COLUMN_ID,T.COLUMN_NAME,
		T.DATA_TYPE,T.DATA_LENGTH,COALESCE(T.DATA_PRECISION,0),COALESCE(T.DATA_SCALE,0),
		T.NULLABLE,T.DATA_DEFAULT,COALESCE(K.POSITION,0),T.VIRTUAL_COLUMN,T.HIDDEN_COLUMN
		FROM USER_OBJECTS O JOIN USER_TAB_COLS T ON T.TABLE_NAME=O.OBJECT_NAME
		LEFT JOIN (SELECT C.TABLE_NAME,CC.COLUMN_NAME,CC.POSITION FROM USER_CONSTRAINTS C
			JOIN USER_CONS_COLUMNS CC ON C.TABLE_NAME=CC.TABLE_NAME AND C.CONSTRAINT_NAME=CC.CONSTRAINT_NAME
			WHERE C.CONSTRAINT_TYPE='P' AND C.STATUS='ENABLED' AND C.VALIDATED='VALIDATED'
				AND C.DEFERRABLE='NOT DEFERRABLE' AND C.DEFERRED='IMMEDIATE') K
			ON T.TABLE_NAME=K.TABLE_NAME AND T.COLUMN_NAME=K.COLUMN_NAME
		WHERE O.OBJECT_TYPE='TABLE' AND O.STATUS='VALID' AND O.OBJECT_NAME=?
		AND NOT EXISTS (SELECT 1 FROM USER_CONSTRAINTS C WHERE C.TABLE_NAME=O.OBJECT_NAME AND C.CONSTRAINT_TYPE<>'P')
		ORDER BY T.COLUMN_ID`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []controlColumn
	var declarations, keys []string
	for rows.Next() {
		var c controlColumn
		var virtual, hidden string
		if err := rows.Scan(&c.Table, &c.PhysicalID, &c.Ordinal, &c.Name, &c.Type, &c.Length,
			&c.Precision, &c.Scale, &c.Nullable, &c.Default, &c.Key, &virtual, &hidden); err != nil {
			return nil, err
		}
		if c.Table != name || c.PhysicalID <= 0 || physical != 0 && c.PhysicalID != physical ||
			c.Ordinal != len(columns)+1 || c.Precision != 0 || c.Scale != 0 || virtual != "NO" || hidden != "NO" ||
			strings.ContainsAny(c.Name, " ,()") || c.Nullable != "Y" && c.Nullable != "N" {
			return nil, artifact.ErrInvalid
		}
		decl := c.Name + " " + c.Type
		switch {
		case c.Type == "VARCHAR":
			decl += fmt.Sprintf("(%d)", c.Length)
		case c.Type == "BIGINT" && c.Length == 8, c.Type == "INT" && c.Length == 4:
		default:
			return nil, artifact.ErrInvalid
		}
		if c.Default.Valid {
			if c.Default.String != "0" {
				return nil, artifact.ErrInvalid
			}
			decl += " DEFAULT 0"
		}
		if c.Nullable == "N" {
			decl += " NOT NULL"
		}
		if c.Key != 0 {
			if c.Key != len(keys)+1 {
				return nil, artifact.ErrInvalid
			}
			keys = append(keys, c.Name)
		}
		declarations = append(declarations, decl)
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, body, _ := strings.Cut(ddl, " (")
	declarations = append(declarations, "PRIMARY KEY ("+strings.Join(keys, ",")+")")
	if strings.Join(declarations, ", ")+")" != strings.Join(strings.Fields(body), " ") {
		return nil, artifact.ErrInvalid
	}
	return columns, nil
}

func (m *migration) controlHash(ctx context.Context, proofs []controlProof) (string, error) {
	var columns []controlColumn
	for i, ddl := range controls {
		var physical int64
		if proofs != nil {
			physical = proofs[i].PhysicalID
		}
		cols, err := m.controlColumns(ctx, controlName(ddl), ddl, physical)
		if err != nil {
			return "", err
		}
		columns = append(columns, cols...)
	}
	slices.SortStableFunc(columns, func(a, b controlColumn) int { return cmp.Compare(a.Table, b.Table) })
	return artifact.Hash(columns)
}

func controlName(ddl string) string { return strings.Fields(ddl)[2] }

// The target ledger cannot journal its own creation. A small local journal
// binds its five steps to the approved run before any control DDL is sent.
type controlProof struct {
	Name         string `json:"name"`
	ExpectedHash string `json:"expected_hash"`
	PhysicalID   int64  `json:"physical_id"`
}

type bootstrapJournal struct {
	Prerequisites *prerequisiteJournal `json:"prerequisites,omitempty"`
	IdentityHash  string               `json:"identity_hash"`
	Steps         []controlProof       `json:"steps"`
	Confirmed     int                  `json:"confirmed"`
	Hash          string               `json:"hash,omitempty"`
}

func (j bootstrapJournal) digest() string {
	j.Hash = ""
	h, _ := artifact.Hash(j)
	return h
}

func readBootstrap(dir string, id load.Identity) (bootstrapJournal, error) {
	sum, _ := artifact.Hash(id)
	raw, err := artifact.ReadFile(filepath.Join(dir, "bootstrap.json"), catalog.MaxBytes)
	if errors.Is(err, os.ErrNotExist) {
		j := bootstrapJournal{IdentityHash: sum}
		for _, ddl := range controls {
			j.Steps = append(j.Steps, controlProof{Name: controlName(ddl), ExpectedHash: artifact.SHA256([]byte(ddl))})
		}
		return j, err
	}
	var j bootstrapJournal
	if err != nil || artifact.Decode(raw, &j) != nil || j.Hash != j.digest() || j.IdentityHash != sum ||
		len(j.Steps) != len(controls) || j.Confirmed < 0 || j.Confirmed > len(controls) {
		return j, artifact.ErrInvalid
	}
	// Preserve the old control journal bound. Each approved function adds
	// two digests, a status, a physical ID and fixed JSON punctuation.
	limit := 1 << 16
	if j.Prerequisites != nil {
		if !j.Prerequisites.validPrefix(j.Confirmed > 0 || j.Steps[0].PhysicalID != 0) {
			return j, artifact.ErrInvalid
		}
		limit += 320 * len(j.Prerequisites.Steps)
	}
	if len(raw) > limit {
		return j, artifact.ErrInvalid
	}
	for i, step := range j.Steps {
		if step.Name != controlName(controls[i]) || step.ExpectedHash != artifact.SHA256([]byte(controls[i])) ||
			step.PhysicalID < 0 || i < j.Confirmed && step.PhysicalID == 0 || i > j.Confirmed && step.PhysicalID != 0 {
			return j, artifact.ErrInvalid
		}
	}
	return j, nil
}

func (m *migration) bootstrap(ctx context.Context, dir string, functions []initialStep, freeze func() error) ([]controlProof, error) {
	j, err := readBootstrap(dir, m.owner)
	save := func() error {
		j.Hash = j.digest()
		return artifact.ReplaceJSON(filepath.Join(dir, "bootstrap.json"), j)
	}
	if errors.Is(err, os.ErrNotExist) {
		if m.empty(ctx) != nil {
			return nil, artifact.ErrInvalid
		}
		j.Prerequisites = newPrerequisiteJournal(functions)
		if err := save(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}

	if err := m.installPrerequisites(ctx, functions, &j, save, freeze); err != nil {
		return nil, err
	}
	var steps []initialStep
	for i, proof := range j.Steps {
		d, err := m.creation("TABLE", proof.Name, proof.Name, controls[i])
		if err != nil {
			return nil, err
		}
		steps = append(steps, initialStep{creation: d, physical: proof.PhysicalID, published: i < j.Confirmed})
	}
	if j.Confirmed < len(controls) {
		objects, err := m.namespaceObjects(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range functions {
			key := objectKey{"FUNCTION", s.name}
			if objects[key] != s.physical {
				return nil, artifact.ErrInvalid
			}
			delete(objects, key)
		}
		if _, err := matchPrefix(objects, steps, false, false); err != nil {
			return nil, err
		}
	}
	for i, s := range steps {
		confirm := func(actual string, id int64) error {
			_, err := m.controlColumns(ctx, actual, controls[i], id)
			return err
		}
		anchor := func(id int64) error {
			j.Steps[i].PhysicalID = id
			return save()
		}
		if _, err := m.publish(ctx, s.creation, s.physical, s.published, confirm, anchor, freeze); err != nil {
			return nil, err
		}
		if i == 0 {
			if err := m.claimNamespace(ctx, j.Confirmed == 0); err != nil {
				return nil, err
			}
		}
		if i == j.Confirmed {
			j.Confirmed++
			if err := save(); err != nil {
				return nil, err
			}
		}
	}
	return j.Steps, nil
}

func (m *migration) claimNamespace(ctx context.Context, initial bool) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	var count int
	if err := m.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM MIGRATION_JOBS").Scan(&count); err != nil {
		return err
	}
	if count == 0 && initial {
		if err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO MIGRATION_JOBS
			(NAMESPACE_KEY,OWNER_RUN_ID,PLAN_HASH,CAPTURE_HASH,TARGET_IDENTITY,SOURCE_IDENTITY,EPOCH_HASH,
			 PROFILE_ID,MAPPING_VERSION,ENCODING_VERSION,WRITE_STRATEGY,JOB_STATE)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,'PREPARING')`, ownerArgs(m.owner)...)); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
	} else if count != 1 {
		return artifact.ErrInvalid
	}
	state, err := m.job(ctx, m.owner)
	if err != nil || state != "PREPARING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}
