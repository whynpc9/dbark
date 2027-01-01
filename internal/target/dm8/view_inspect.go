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

func (m *migration) inspectView(ctx context.Context, p plan.Plan, entry plan.Entry) (verify.ViewShape, error) {
	out := verify.ViewShape{ID: entry.StableID}
	o := entry.Physical()
	var definition string
	err := m.control.QueryRowContext(ctx, `SELECT O.OBJECT_ID,V.TEXT FROM USER_OBJECTS O
  JOIN USER_VIEWS V ON V.VIEW_NAME=O.OBJECT_NAME
  WHERE O.OBJECT_TYPE='VIEW' AND O.STATUS='VALID' AND O.OBJECT_NAME=?
  AND V.TEXT_LENGTH BETWEEN 1 AND 1048576`, o.Name).Scan(&out.PhysicalID, &definition)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if out.PhysicalID <= 0 || definition == "" {
		return out, nil
	}
	rows, err := m.control.QueryContext(ctx, `SELECT COLUMN_NAME,DATA_TYPE,NULLABLE,
 CASE WHEN DATA_TYPE IN ('BINARY','VARBINARY') THEN DATA_LENGTH ELSE CHAR_LENGTH END,
 COALESCE(DATA_PRECISION,0),COALESCE(DATA_SCALE,0),HIDDEN_COLUMN
 FROM USER_TAB_COLS WHERE TABLE_NAME=? ORDER BY COLUMN_ID`, o.Name)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var cols []columnShape
	for rows.Next() {
		var col columnShape
		var hidden string
		if err := rows.Scan(&col.Name, &col.Type, &col.Nullable, &col.Width, &col.Precision, &col.Scale, &hidden); err != nil {
			return out, err
		}
		col.Hidden = hidden != "NO"
		cols = append(cols, col)
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil {
		return out, err
	}
	if !slices.EqualFunc(cols, o.Columns, viewColumnMatches) {
		return out, nil
	}

	want := map[objectKey]bool{}
	for _, other := range p.Objects {
		if slices.Contains(entry.Conversion.Dependencies, other.StableID) {
			want[objectKey{strings.ToUpper(other.Kind), other.PhysicalName()}] = true
		}
	}
	deps, err := m.control.QueryContext(ctx, `SELECT DISTINCT REFERENCED_OWNER,REFERENCED_TYPE,REFERENCED_NAME
 FROM USER_DEPENDENCIES WHERE TYPE='VIEW' AND NAME=?`, o.Name)
	if err != nil {
		return out, err
	}
	defer deps.Close()
	exact := len(want) == len(entry.Conversion.Dependencies)
	for deps.Next() {
		var owner string
		var key objectKey
		if err := deps.Scan(&owner, &key.kind, &key.name); err != nil {
			return out, err
		}
		if owner != m.id.Namespace || !want[key] {
			exact = false
		}
		delete(want, key)
	}
	if err := errors.Join(deps.Close(), deps.Err()); err != nil {
		return out, err
	}
	if !exact || len(want) > 0 {
		return out, nil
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
