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

// TrackSource binds an already checked private run or incomplete export.
// Install before creating workers so all copies of Reader share the latch.
func (r *Reader) TrackSource(dir string) error {
	if r.offline() {
		return nil
	}
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer root.Close()
	if _, err := root.Lstat(brokenEpoch); !errors.Is(err, os.ErrNotExist) {
		return failure.ErrContinuity
	}
	r.continuity = &continuity{dir: dir}
	return r.CheckFreeze()
}

func (r *Reader) invalidate(err error) error {
	c := r.continuity
	if c == nil || !c.lost.CompareAndSwap(false, true) {
		return err
	}
	root, openErr := artifact.PrivateRoot(c.dir, false)
	if openErr != nil {
		return errors.Join(err, artifact.ErrInvalid)
	}
	defer root.Close()
	if artifact.WriteNewAt(root, brokenEpoch, []byte("source continuity lost\n")) != nil || artifact.SyncDirectory(root) != nil {
		return errors.Join(err, artifact.ErrInvalid)
	}
	return err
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
