//go:build dm8

package dm8

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"strings"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/value"
)

// For a transformation plan, check every written column before sealing a
// receipt. A silent cast or truncation must roll back the claim. This ordered
// per-range check is not a substitute for the independent full verification.
type writeCheck struct {
	encoder value.Encoder
	sum     hash.Hash
	rows    int64
}

func newWriteCheck(o plan.Entry) (*writeCheck, error) {
	enc, err := value.New(o.StableID, plan.TransformRules, o.Columns)
	if err != nil {
		return nil, err
	}
	return &writeCheck{encoder: enc, sum: sha256.New()}, nil
}

func (w *writeCheck) add(row []any) error {
	d, err := w.encoder.RowHash(row)
	if err != nil {
		return errors.Join(target.ErrIncomplete, err)
	}
	w.sum.Write(d[:])
	w.rows++
	return nil
}

func (w *writeCheck) check(ctx context.Context, tx queryer, o plan.Entry, chunk capture.Chunk) error {
	key := quoteColumn(o.Physical().PrimaryKey[0])
	var clauses []string
	var args []any
	if chunk.After != nil {
		clauses = append(clauses, key+">?")
		args = append(args, *chunk.After)
	}
	if chunk.Through != nil {
		clauses = append(clauses, key+"<=?")
		args = append(args, *chunk.Through)
	}
	var suffix string
	if len(clauses) > 0 {
		suffix = " WHERE " + strings.Join(clauses, " AND ")
	}
	got := writeCheck{encoder: w.encoder, sum: sha256.New()}
	err := scanStored(ctx, tx, o, suffix+" ORDER BY "+key+" ASC", args, got.add)
	if err != nil {
		if errors.Is(err, value.ErrValue) {
			return errors.Join(target.ErrIncomplete, err)
		}
		return err
	}
	if got.rows != chunk.Rows || got.rows != w.rows || !bytes.Equal(got.sum.Sum(nil), w.sum.Sum(nil)) {
		return target.ErrIncomplete
	}
	return nil
}

// The disposable probe deliberately offers scale 9 to a scale 8 column.
// Both writes report one affected row. Only one retains its original value.
func (f *fixture) storedProjection(ctx context.Context) error {
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	o := plan.Entry{TargetName: f.values, Object: catalog.Object{StableID: "readback", Structure: catalog.Structure{
		PrimaryKey: []string{"ID"}, Columns: []catalog.Column{{Name: "ID", Type: "int"}, {Name: "AMOUNT", Type: "decimal", Precision: 38, Scale: 9}},
	}}}
	for i, amount := range []string{"1.200000000", "1.200000001"} {
		lo, hi := int64(200+i), int64(201+i)
		check, err := newWriteCheck(o)
		if err != nil || check.add([]any{hi, amount}) != nil {
			return errGolden
		}
		if err := exactlyOne(tx.ExecContext(ctx, o.InsertSQL(), hi, amount)); err != nil {
			return err
		}
		err = check.check(ctx, tx, o, capture.Chunk{After: &lo, Through: &hi, Rows: 1})
		if i == 0 && err != nil || i == 1 && !errors.Is(err, target.ErrIncomplete) {
			return errGolden
		}
	}
	if err := tx.Rollback(); err != nil {
		return err
	}
	var n int
	if err := f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+f.values+" WHERE ID IN (201,202)").Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errGolden
	}
	return nil
}
