package probe

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

// This source recycles the same two bytes across rows and poisons them at
// close. Retaining a borrowed slice in a queue will corrupt the earlier row.
type reusedRows struct {
	index                       int
	buf                         [2]byte
	terminal, scanErr, closeErr error
}

func (r *reusedRows) Next() bool {
	r.index++
	return r.index <= 2
}
func (r *reusedRows) Scan(dst ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if r.index == 1 {
		r.buf = [2]byte{0, 0x11}
	} else {
		r.buf = [2]byte{0xff, 0x22}
	}
	*dst[0].(*any) = r.buf[:]
	if len(dst) > 1 {
		*dst[1].(*any) = int64(r.index)
	}
	return nil
}
func (r *reusedRows) Err() error { return r.terminal }
func (r *reusedRows) Close() error {
	clear(r.buf[:])
	return r.closeErr
}

func TestSourceContractWithReusedBuffer(t *testing.T) {
	ctx := t.Context()
	if !normalStream(ctx, &reusedRows{}) {
		t.Fatal("owned data changed or view stayed valid")
	}
	failure := errors.New("injected stream failure")
	isFailure := func(err error) bool { return errors.Is(err, failure) }
	if !abnormalStream(ctx, &reusedRows{terminal: failure}, isFailure) {
		t.Fatal("terminal driver error lost")
	}
	if abnormalStream(ctx, &reusedRows{}, isFailure) || abnormalStream(ctx, &reusedRows{terminal: errors.New("unrelated")}, isFailure) {
		t.Fatal("unrelated failure or clean EOF accepted as injected fault")
	}
	if normalStream(ctx, &reusedRows{closeErr: failure}) || normalStream(ctx, &reusedRows{scanErr: failure}) {
		t.Fatal("close or scan error treated as clean EOF")
	}
}

func TestViewExpiresOnCloseAndCancellation(t *testing.T) {
	for _, cancelFirst := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		s := source.NewStream(&reusedRows{}, 1)
		if !s.Next(ctx) {
			t.Fatal("missing row")
		}
		view := s.Row()
		if cancelFirst {
			cancel()
			if s.Next(ctx) || !errors.Is(s.Err(), context.Canceled) {
				t.Fatal("cancellation was lost")
			}
		} else {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			cancel()
		}
		if _, err := view.Own(); !errors.Is(err, source.ErrExpired) {
			t.Fatal("stale read after close")
		}
	}
}

func TestLossOfPrecisionBlocksContract(t *testing.T) {
	valid := []any{
		"-12345678901234567890123456789.123456789", "中文🧪e\u0301  ", "",
		time.Date(2024, 2, 29, 23, 15, 1, 123456000, time.UTC), time.Date(2024, 2, 29, 17, 30, 1, 123456000, time.UTC),
		[]byte{0, 255, 1, 128}, []byte{}, "00112233-4455-6677-8899-aabbccddeeff", nil,
	}
	for _, test := range []struct {
		name   string
		column int
		value  any
	}{
		{"exact_decimal", 0, float64(-1.2345678901234568e28)},
		{"exact_decimal", 0, "-12345678901234567890123456789.12345678"},
		{"unicode", 1, "中文🧪é  "},
		{"empty_string", 2, nil},
		{"local_timestamp", 3, valid[3].(time.Time).Truncate(time.Millisecond)},
		{"instant", 4, valid[3]},
		{"binary", 5, []byte{0, 255, 1}},
		{"empty_binary", 6, nil},
		{"uuid", 7, "33221100-5544-7766-8899-aabbccddeeff"},
		{"null", 8, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := &profile.Report{
				Profile:  profile.Profile{Environment: profile.Environment{Adapter: source.Postgres}, Capabilities: make(map[string]profile.Capability)},
				Evidence: profile.Evidence{Observations: make(map[string]string)},
			}
			checkValues(r, valid)
			if !passed(r, []string{test.name}) {
				t.Fatal("valid golden rejected")
			}
			bad := append([]any(nil), valid...)
			bad[test.column] = test.value
			checkValues(r, bad)
			if r.Profile.Capabilities[test.name].State != profile.Unsupported || passed(r, []string{test.name}) {
				t.Fatal("silent conversion did not block the contract")
			}
		})
	}
}
