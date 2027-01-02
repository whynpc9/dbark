package samples

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

// FetchSQLServer reads bounded real sample rows from a verified SQL Server
// source database for the approved planned tables. Errors never include row
// values or SQL literals.
func FetchSQLServer(ctx context.Context, db *sql.DB, expected catalog.Source, tables []plan.Entry, limit int, maxValueBytes, maxRowBytes int64) ([]TableData, error) {
	if expected.Kind != "sqlserver" || limit < 1 || limit > MaxLimit || len(tables) == 0 {
		return nil, artifact.ErrInvalid
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var server, database string
	if err := conn.QueryRowContext(ctx, "SELECT CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')), DB_NAME()").Scan(&server, &database); err != nil {
		return nil, err
	}
	if server == "" || artifact.SHA256([]byte(server)) != expected.ServerFingerprint || database != expected.Database {
		return nil, artifact.ErrInvalid
	}
	out := make([]TableData, 0, len(tables))
	total := newSizeBudget(MaxPlaintextBytes)
	for _, e := range tables {
		if e.Kind != "table" || e.Decision != plan.Auto || e.Names == nil || len(e.Columns) == 0 || len(e.Names.Columns) != len(e.Columns) {
			return nil, artifact.ErrInvalid
		}
		td, err := fetchSQLServerTable(ctx, conn, e, limit, maxValueBytes, maxRowBytes, total)
		if err != nil {
			return nil, err
		}
		out = append(out, td)
	}
	return out, nil
}

func fetchSQLServerTable(ctx context.Context, conn *sql.Conn, e plan.Entry, limit int, maxValueBytes, maxRowBytes int64, total *sizeBudget) (TableData, error) {
	selectCols := make([]string, len(e.Columns))
	targetCols := make([]string, len(e.Columns))
	for i, c := range e.Columns {
		selectCols[i] = catalog.QuoteSQLServer(c.Name)
		targetCols[i] = e.Names.Columns[i].Name
	}
	if err := total.take(tableHeaderEstimate(e.StableID, e.PhysicalName(), targetCols)); err != nil {
		return TableData{}, err
	}
	orderBy := "(SELECT NULL)"
	if len(e.PrimaryKey) > 0 {
		pk := make([]string, len(e.PrimaryKey))
		for i, name := range e.PrimaryKey {
			pk[i] = catalog.QuoteSQLServer(name)
		}
		orderBy = strings.Join(pk, ", ")
	}
	query := fmt.Sprintf("SELECT TOP (%d) %s FROM %s.%s ORDER BY %s",
		limit, strings.Join(selectCols, ", "), catalog.QuoteSQLServer(e.Schema), catalog.QuoteSQLServer(e.Name), orderBy)
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return TableData{}, err
	}
	defer rows.Close()
	td := TableData{
		StableID: e.StableID,
		Name:     e.PhysicalName(),
		Columns:  targetCols,
		Rows:     [][]Cell{},
	}
	raw := make([]any, len(e.Columns))
	ptrs := make([]any, len(e.Columns))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	for rows.Next() {
		if len(td.Rows) >= limit {
			return TableData{}, ErrLimit
		}
		if err := rows.Scan(ptrs...); err != nil {
			return TableData{}, err
		}
		cells, err := collectRow(raw, e.Columns, maxValueBytes, maxRowBytes, total)
		if err != nil {
			return TableData{}, err
		}
		td.Rows = append(td.Rows, cells)
	}
	if err := rows.Err(); err != nil {
		return TableData{}, err
	}
	return td, nil
}

// collectRow converts one scanned row while enforcing per-value, per-row and
// cross-table cumulative budgets before retaining the row.
func collectRow(raw []any, cols []catalog.Column, maxValueBytes, maxRowBytes int64, total *sizeBudget) ([]Cell, error) {
	if err := total.take(4); err != nil {
		return nil, err
	}
	cells := make([]Cell, len(raw))
	var rowBytes int64
	for i, v := range raw {
		cell, size, err := encodeCell(v, cols[i], maxValueBytes)
		if err != nil {
			return nil, err
		}
		rowBytes += size
		if maxRowBytes > 0 && rowBytes > maxRowBytes {
			return nil, ErrLimit
		}
		if err := total.take(cellEncodedEstimate(cell)); err != nil {
			return nil, err
		}
		cells[i] = cell
	}
	return cells, nil
}

func encodeCell(v any, col catalog.Column, maxValueBytes int64) (Cell, int64, error) {
	if v == nil {
		return Cell{Null: true}, 0, nil
	}
	checkSize := func(n int64) error {
		if maxValueBytes > 0 && n > maxValueBytes {
			return ErrLimit
		}
		return nil
	}
	switch x := v.(type) {
	case bool:
		return Cell{Kind: "bool", Value: strconv.FormatBool(x)}, 1, nil
	case int64:
		return Cell{Kind: "int", Value: strconv.FormatInt(x, 10)}, 8, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return Cell{}, 0, artifact.ErrInvalid
		}
		return Cell{Kind: "float", Value: strconv.FormatFloat(x, 'g', -1, 64)}, 8, nil
	case time.Time:
		// The offset is part of a datetimeoffset source value. Converting
		// it to UTC is a separate migration transform, outside sampling.
		if !strings.EqualFold(col.Type, "datetimeoffset") {
			x = x.UTC()
		}
		s := x.Format(time.RFC3339Nano)
		return Cell{Kind: "time", Value: s}, int64(len(s)), nil
	case string:
		if err := checkSize(int64(len(x))); err != nil {
			return Cell{}, 0, err
		}
		if !utf8.ValidString(x) {
			return Cell{}, 0, artifact.ErrInvalid
		}
		return Cell{Kind: "text", Value: x}, int64(len(x)), nil
	case []byte:
		if err := checkSize(int64(len(x))); err != nil {
			return Cell{}, 0, err
		}
		// go-mssqldb returns SQL Server decimal/numeric/money as ASCII []byte.
		t := strings.ToLower(col.Type)
		if t == "decimal" || t == "numeric" || t == "money" || t == "smallmoney" {
			s := string(x)
			return Cell{Kind: "decimal", Value: s}, int64(len(s)), nil
		}
		return Cell{Kind: "binary_base64", Value: base64.StdEncoding.EncodeToString(x)}, int64(len(x)), nil
	default:
		return Cell{}, 0, artifact.ErrInvalid
	}
}
