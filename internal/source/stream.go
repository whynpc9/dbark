package source

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
)

// Rows is implemented by *sql.Rows and by the reusable-buffer test source.
type Rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}

// Stream is single-reader. Only the result of Own may cross a queue boundary.
type Stream struct {
	rows       Rows
	values     []any
	dst        []any
	generation uint64
	valid      bool
	closed     bool
	err        error
}

type RowView struct {
	stream     *Stream
	generation uint64
}

var ErrExpired = errors.New("row view expired")

func NewStream(rows Rows, columns int) *Stream {
	s := &Stream{rows: rows, values: make([]any, columns), dst: make([]any, columns)}
	for i := range s.values {
		s.dst[i] = &s.values[i]
	}
	return s
}

func (s *Stream) Next(ctx context.Context) bool {
	if s.closed {
		return false
	}
	s.valid = false
	s.generation++
	if err := ctx.Err(); err != nil {
		s.err = err
	} else if !s.rows.Next() {
		s.err = s.rows.Err()
		if s.err == nil {
			s.err = ctx.Err()
		}
	} else if err := s.rows.Scan(s.dst...); err != nil {
		s.err = err
	} else {
		s.valid = true
		return true
	}
	s.Close()
	return false
}

func (s *Stream) Row() RowView {
	return RowView{stream: s, generation: s.generation}
}

func (s *Stream) Err() error { return s.err }

func (s *Stream) Close() error {
	if !s.closed {
		s.closed, s.valid = true, false
		clear(s.values)
		s.err = errors.Join(s.err, s.rows.Close())
	}
	return s.err
}

// Own copies every borrowed byte slice, preserving nil versus empty data.
// The other database/sql driver.Value types used here are immutable values.
func (v RowView) Own() ([]any, error) {
	s := v.stream
	if s == nil || !s.valid || v.generation != s.generation {
		return nil, ErrExpired
	}
	owned := make([]any, len(s.values))
	for i, value := range s.values {
		switch b := value.(type) {
		case []byte:
			value = bytes.Clone(b)
		case sql.RawBytes:
			value = bytes.Clone(b)
		}
		owned[i] = value
	}
	return owned, nil
}
