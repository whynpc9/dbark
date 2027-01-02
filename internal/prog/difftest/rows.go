package difftest

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/value"
)

// Bound the hashes retained for any one set. Server-side work has its own
// deadline. A limit is a refusal, never an instruction to compare a prefix.
const (
	MaxRows       = 100_000
	MaxColumns    = 256
	resultBuckets = 4
)

var ErrObservation = errors.New("incomplete or unsupported procedure observation")

// Digest includes schema even for zero rows. Ordered and unordered sets
// use the same value encoder and differ only in how they combine row hashes.
type Digest struct {
	Schema string `json:"schema_hash"`
	Count  int64  `json:"rows"`
	Hash   string `json:"digest"`
}

type Set struct {
	Ordered  Digest
	Multiset Digest
}

type hashes struct {
	encoder value.Encoder
	rows    []value.Hash
}

func (h *hashes) add(row []any) error {
	if len(h.rows) >= MaxRows {
		return ErrObservation
	}
	sum, err := h.encoder.RowHash(row)
	if err != nil {
		return ErrObservation
	}
	h.rows = append(h.rows, sum)
	return nil
}

func (h *hashes) summarize(ordered bool) (Set, error) {
	s := Set{}
	d := Digest{Schema: hex.EncodeToString(h.encoder.Schema[:]), Count: int64(len(h.rows))}
	if ordered {
		hasher := sha256.New()
		hasher.Write([]byte("dbark-prog-ordered-v1"))
		hasher.Write(h.encoder.Schema[:])
		for _, row := range h.rows {
			hasher.Write(row[:])
		}
		d.Hash = hex.EncodeToString(hasher.Sum(nil))
		s.Ordered = d
	}
	unordered, err := multiset.InMemory(h.encoder.Schema, h.rows, resultBuckets)
	if err != nil || unordered.Scanned != d.Count {
		return Set{}, ErrObservation
	}
	d.Hash = unordered.Digest
	s.Multiset = d
	return s, nil
}

// TableDigest scans every column, including computed ones. An independent
// COUNT must agree before the summary can take part in a verdict.
func TableDigest(t Table, count int64, scan multiset.Scan) (Digest, error) {
	if count < 0 || count > MaxRows {
		return Digest{}, ErrObservation
	}
	var cols []catalog.Column
	for _, f := range t.Columns {
		cols = append(cols, f.Column)
	}
	enc, err := value.New(t.StableID, Rules, cols)
	if err != nil {
		return Digest{}, ErrObservation
	}
	h := hashes{encoder: enc}
	if err := scan(h.add); err != nil {
		return Digest{}, err
	}
	if count != int64(len(h.rows)) {
		return Digest{}, ErrObservation
	}
	s, err := h.summarize(false)
	return s.Multiset, err
}

// ResultColumn describes a comparison type and how that side independently
// decodes the native driver value. Drivers' physical type names never enter
// the digest. The column name and position do.
type ResultColumn struct {
	Column catalog.Column
	Decode func(any) (any, error)
}

type ColumnDecoder func(*sql.ColumnType) (ResultColumn, error)

// ReadSet leaves the caller at the next result-set boundary. Metadata and
// every row must be proved, even if the table happens to be empty.
func ReadSet(rows *sql.Rows, decode ColumnDecoder) (Set, error) {
	meta, err := rows.ColumnTypes()
	if err != nil {
		return Set{}, err
	}
	if len(meta) == 0 || len(meta) > MaxColumns {
		return Set{}, ErrObservation
	}
	fields := make([]catalog.Column, len(meta))
	decoders := make([]func(any) (any, error), len(meta))
	raw, dest := make([]any, len(meta)), make([]any, len(meta))
	for i, m := range meta {
		col, err := decode(m)
		if err != nil || col.Decode == nil || m.Name() == "" || !utf8.ValidString(m.Name()) || strings.ContainsRune(m.Name(), utf8.RuneError) {
			return Set{}, ErrObservation
		}
		fields[i] = col.Column
		fields[i].Name, fields[i].Ordinal, fields[i].Nullable = m.Name(), i+1, true
		decoders[i] = col.Decode
		dest[i] = &raw[i]
	}
	enc, err := value.New("prog_result_set", Rules, fields)
	if err != nil {
		return Set{}, ErrObservation
	}
	h := hashes{encoder: enc}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return Set{}, err
		}
		for i, v := range raw {
			if v == nil {
				continue
			}
			if raw[i], err = decoders[i](v); err != nil || raw[i] == nil {
				return Set{}, ErrObservation
			}
		}
		if err := h.add(raw); err != nil {
			return Set{}, err
		}
	}
	if err := rows.Err(); err != nil {
		return Set{}, err
	}
	return h.summarize(true)
}

// ReadTable retains rows only for the fixture readback. Post-call tables can
// be much larger, so their contents are reduced to bounded hashes as we scan.
func ReadTable(t Table, count int64, rows *sql.Rows, scan func(*sql.Rows, []Field) ([]any, error), keep bool) (Digest, [][]any, error) {
	defer rows.Close()
	var saved [][]any
	d, err := TableDigest(t, count, func(add func([]any) error) error {
		for rows.Next() {
			r, err := scan(rows, t.Columns)
			if err != nil {
				return err
			}
			if err := add(r); err != nil {
				return err
			}
			if keep {
				saved = append(saved, r)
			}
		}
		if rows.NextResultSet() {
			return ErrObservation
		}
		return rows.Err()
	})
	return d, saved, err
}
