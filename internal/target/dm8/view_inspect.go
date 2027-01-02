//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/verify"
)

func viewColumnMatches(got columnShape, want catalog.Column) bool {
	// DM declares view outputs nullable, even for projected primary keys.
	// Compare the physical projection and enforce NULLs in the row encoder.
	want.Nullable = true
	switch got.Type {
	case "INTEGER":
		got.Type = "INT"
	case "DEC":
		got.Type = "DECIMAL"
	}
	if got.Type == "VARCHAR" && got.Scale == 0 && (want.Type == "varchar" || want.Type == "nvarchar") {
		// Concatenation reports a byte capacity, unlike a projected CHAR-length
		// column. A multibyte result must still fit the original domain.
		return got.Name == want.Name && !got.Hidden && got.Nullable == "Y" && got.Width >= want.MaxBytes
	}
	return got.matches(want)
}

// The data catalog, program approvals and DM8 each name scalar
// functions differently. Match their identities before reading the edge.
func viewDependencyKey(p plan.Plan, o plan.Entry) (objectKey, bool) {
	name := o.PhysicalName()
	switch o.Kind {
	case "table", "view":
		return objectKey{strings.ToUpper(o.Kind), name}, true
	case "sql_scalar_function":
		if p.Prerequisites != nil {
			u, ok := p.Prerequisites.Find(o.StableID)
			if ok && u.Kind == inventory.ScalarFunction && u.Name == name {
				return objectKey{"FUNCTION", name}, true
			}
		}
	}
	return objectKey{}, false
}

func (m *migration) inspectView(ctx context.Context, p plan.Plan, entry plan.Entry) (verify.ViewShape, error) {
	out := verify.ViewShape{ID: entry.StableID}
	o := entry.Physical()
	id, definition, cols, err := readView(ctx, m.control, o.Name)
	out.PhysicalID = id
	if err != nil || id <= 0 || !slices.EqualFunc(cols, o.Columns, viewColumnMatches) {
		return out, err
	}

	want := map[objectKey]bool{}
	for _, other := range p.Objects {
		if slices.Contains(entry.Conversion.Dependencies, other.StableID) {
			key, ok := viewDependencyKey(p, other)
			if !ok {
				return out, nil
			}
			want[key] = true
		}
	}
	exact, err := viewDependencies(ctx, m.control, m.id.Namespace, o.Name, want, len(entry.Conversion.Dependencies))
	if err != nil || !exact {
		return out, err
	}
	// USER_VIEWS stores the server's normalized text. Bind it after CREATE,
	// independently of our rendered query, and require both on every restart.
	out.Fingerprint, err = artifact.Hash(struct {
		Approved, Observed string
		Columns            []columnShape
		Dependencies       []string
	}{entry.Conversion.SelectHash, artifact.SHA256([]byte(definition)), cols, entry.Conversion.Dependencies})
	out.Matches = err == nil
	return out, err
}

// readView uses the same physical catalog evidence for migration and
// sandbox views. A missing or invalid view has no verifiable identity.
func readView(ctx context.Context, conn *sql.Conn, name string) (int64, string, []columnShape, error) {
	var id int64
	var definition string
	err := conn.QueryRowContext(ctx, `SELECT O.OBJECT_ID,V.TEXT FROM USER_OBJECTS O
  JOIN USER_VIEWS V ON V.VIEW_NAME=O.OBJECT_NAME
  WHERE O.OBJECT_TYPE='VIEW' AND O.STATUS='VALID' AND O.OBJECT_NAME=?
  AND V.TEXT_LENGTH BETWEEN 1 AND 1048576`, name).Scan(&id, &definition)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil, nil
	}
	if err != nil {
		return 0, "", nil, err
	}
	if id <= 0 || definition == "" {
		return 0, "", nil, nil
	}
	rows, err := conn.QueryContext(ctx, `SELECT COLUMN_NAME,DATA_TYPE,NULLABLE,
 CASE WHEN DATA_TYPE IN ('BINARY','VARBINARY') THEN DATA_LENGTH ELSE CHAR_LENGTH END,
 COALESCE(DATA_PRECISION,0),COALESCE(DATA_SCALE,0),HIDDEN_COLUMN
 FROM USER_TAB_COLS WHERE TABLE_NAME=? ORDER BY COLUMN_ID`, name)
	if err != nil {
		return 0, "", nil, err
	}
	defer rows.Close()
	var cols []columnShape
	for rows.Next() {
		var col columnShape
		var hidden string
		if err := rows.Scan(&col.Name, &col.Type, &col.Nullable, &col.Width, &col.Precision, &col.Scale, &hidden); err != nil {
			return 0, "", nil, err
		}
		col.Hidden = hidden != "NO"
		cols = append(cols, col)
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil {
		return 0, "", nil, err
	}
	return id, definition, cols, nil
}

// viewDependencies consumes want, requiring every referenced object once
// and refusing other owners, kinds and unplanned objects.
func viewDependencies(ctx context.Context, conn *sql.Conn, namespace, name string, want map[objectKey]bool, count int) (bool, error) {
	deps, err := conn.QueryContext(ctx, `SELECT DISTINCT REFERENCED_OWNER,REFERENCED_TYPE,REFERENCED_NAME
 FROM USER_DEPENDENCIES WHERE TYPE='VIEW' AND NAME=?`, name)
	if err != nil {
		return false, err
	}
	defer deps.Close()
	exact := len(want) == count
	for deps.Next() {
		var owner string
		var key objectKey
		if err := deps.Scan(&owner, &key.kind, &key.name); err != nil {
			return false, err
		}
		if owner != namespace || !want[key] {
			exact = false
		}
		delete(want, key)
	}
	if err := errors.Join(deps.Close(), deps.Err()); err != nil {
		return false, err
	}
	return exact && len(want) == 0, nil
}
