package capture

import (
	"context"
	"errors"
	"os"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/failure"
)

// This negative evidence is independent of the replaceable run cache.
// A missing marker never proves continuity. In particular it cannot prove
// that a writer did not change the source between two operator checks.
const brokenEpoch = "source-interrupted"

type continuity struct {
	dir  string
	lost atomic.Bool
}

type scanPurpose uint8

const (
	preflightRows scanPurpose = iota
	transferRows
	compareRows
)

type scanEvidence struct {
	purpose          scanPurpose
	observed, sealed []Domain
}

// Each column partitions the rows into NULLs, unchanged non-NULLs and
// transformed non-NULLs. No suffix (in any order) can undo an excess in
// any of those groups. A deficit proves nothing until normal EOF.
func (s scanEvidence) exceedsPreflight() bool {
	if s.purpose == preflightRows {
		return false
	}
	if len(s.observed) != len(s.sealed) {
		return true
	}
	for i := range s.observed {
		got, want := &s.observed[i], &s.sealed[i]
		if got.Checked-got.NonNull > want.Checked-want.NonNull ||
			got.NonNull-got.Affected > want.NonNull-want.Affected ||
			got.Affected > want.Affected {
			return true
		}
	}
	return false
}

// Only a live re-read can contradict a successful preflight. Stop all
// writers, but let a read-only comparison finish its failed report.
func (r *Reader) rowFailure(s scanEvidence, err error) error {
	// A local byte limit is not evidence by itself. Columns already
	// decoded in this row can still disprove the sealed totals.
	if s.purpose == preflightRows || !errors.Is(err, ErrValue) && !s.exceedsPreflight() {
		return err
	}
	if s.purpose == compareRows {
		return errors.Join(err, r.recordBreak())
	}
	return r.invalidate(err)
}

// A comparison may continue collecting differences. A transfer must
// stop before handing another batch to its writer.
func (r *Reader) contentDrift(purpose scanPurpose) error {
	if purpose == compareRows {
		return r.recordBreak()
	}
	return r.invalidate(artifact.ErrInvalid)
}

func checkContinuity(dir string) error {
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer root.Close()
	if _, err := root.Lstat(brokenEpoch); !errors.Is(err, os.ErrNotExist) {
		return failure.ErrContinuity
	}
	return nil
}

// TrackSource binds a checked run, incomplete export or live table spool.
// Install before creating workers so all copies of Reader share the latch.
func (r *Reader) TrackSource(dir string) error {
	if r.offline() {
		return nil
	}
	if err := checkContinuity(dir); err != nil {
		return err
	}
	if r.continuity == nil {
		r.continuity = &continuity{dir: dir}
	} else if r.continuity.dir != dir {
		return artifact.ErrInvalid
	}
	return r.CheckFreeze()
}

func (r *Reader) invalidate(err error) error {
	c := r.continuity
	if c == nil || !c.lost.CompareAndSwap(false, true) {
		return err
	}
	if markErr := r.recordBreak(); markErr != nil {
		return errors.Join(err, markErr)
	}
	return err
}

// A single range or count can prove drift even when the audit still looks
// valid. Preserve that evidence immediately, but let read-only verification
// finish its mismatch report. Writers also stop via invalidate.
func (r *Reader) recordBreak() error {
	if r.continuity == nil || r.offline() {
		return nil
	}
	root, err := artifact.PrivateRoot(r.continuity.dir, false)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer root.Close()
	err = artifact.WriteNewAt(root, brokenEpoch, []byte("source continuity lost\n"))
	if err != nil && !errors.Is(err, os.ErrExist) || artifact.SyncDirectory(root) != nil {
		return artifact.ErrInvalid
	}
	return nil
}

// Only errors from the source driver reach this boundary. In particular a
// failed target write inside a scan callback is not a source disconnect.
func (r *Reader) sourceError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || r.offline() {
		return err
	}
	if errors.Is(err, artifact.ErrInvalid) || errors.Is(err, ErrFreeze) {
		return r.invalidate(err)
	}
	if r.Epoch.Audit == nil && failure.Classify(err) == failure.Connection {
		return r.invalidate(errors.Join(failure.ErrContinuity, err))
	}
	return err
}
