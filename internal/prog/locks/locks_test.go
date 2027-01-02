package locks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

func sets(t *testing.T, n int) (string, []*Set) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "prog")
	root, err := artifact.PrivateRoot(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	var out []*Set
	for range n {
		s, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		if !s.Of(root) {
			t.Fatal("not of its own directory")
		}
		t.Cleanup(func() { s.Close() })
		out = append(out, s)
	}
	return dir, out
}

func busy(err error) bool {
	var b *BusyError
	return errors.As(err, &b)
}

func TestModesAndRelease(t *testing.T) {
	_, s := sets(t, 3)
	try := func(s *Set, m Mode) error { return s.Acquire(t.Context(), "x", m, 0, nil) }
	if err := errors.Join(try(s[0], Shared), try(s[1], Shared)); err != nil {
		t.Fatal(err)
	}
	if err := try(s[2], Exclusive); !busy(err) {
		t.Fatal("a writer got in between readers", err)
	}
	if try(s[0], Exclusive) == nil {
		t.Fatal("silent upgrade")
	}
	s[0].Release("x")
	s[1].Close()
	if err := errors.Join(try(s[2], Exclusive), try(s[2], Shared)); err != nil {
		t.Fatal(err)
	}
	if err := try(s[0], Shared); !busy(err) {
		t.Fatal("a reader got in beside a writer", err)
	}
	if err := s[0].Acquire(t.Context(), "y", Exclusive, 0, nil); err != nil {
		t.Fatal("unrelated name", err)
	}
}

func TestWaitIsBoundedAndCanBeCancelled(t *testing.T) {
	_, s := sets(t, 2)
	if err := s[0].Acquire(t.Context(), "x", Exclusive, 0, nil); err != nil {
		t.Fatal(err)
	}
	calls := 0
	start := time.Now()
	if err := s[1].Acquire(t.Context(), "x", Shared, 60*time.Millisecond, func() { calls++ }); !busy(err) || calls != 1 || time.Since(start) < 60*time.Millisecond {
		t.Fatal(err, calls)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := s[1].Acquire(ctx, "x", Shared, time.Hour, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	// Release only once the second set has encountered contention. This
	// also keeps a timer from closing the first set during test cleanup.
	if err := s[1].Acquire(t.Context(), "x", Exclusive, time.Minute, func() { s[0].Release("x") }); err != nil {
		t.Fatal(err)
	}
}

func TestReadersQueueBehindAWaitingWriter(t *testing.T) {
	_, s := sets(t, 3)
	if err := s[0].AcquireRoot(t.Context(), Shared, 0, nil); err != nil {
		t.Fatal(err)
	}
	waiting, done := make(chan struct{}), make(chan error)
	go func() { done <- s[1].AcquireRoot(t.Context(), Exclusive, time.Minute, func() { close(waiting) }) }()
	<-waiting
	if err := s[2].AcquireRoot(t.Context(), Shared, 0, nil); !busy(err) {
		t.Fatal("a reader passed the writer", err)
	}
	if err := s[0].AcquireRoot(t.Context(), Shared, 0, nil); err != nil {
		t.Fatal("a command blocked itself", err)
	}
	s[0].Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s[1].Close()
	if err := s[2].AcquireRoot(t.Context(), Shared, 0, nil); err != nil {
		t.Fatal(err)
	}
}

// A file system that grants the same exclusive lock twice has no locks.
func TestUnenforcedLocksAreRefused(t *testing.T) {
	if err := enforced(nil); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if err := enforced(errors.New("other")); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if err := enforced(errHeld); err != nil {
		t.Fatal(err)
	}
}

func TestReplacedLockFiles(t *testing.T) {
	dir, s := sets(t, 2)
	file := filepath.Join(dir, Dir, "x.lock")
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be replaced there")
	}
	if err := s[0].Acquire(t.Context(), "x", Exclusive, 0, nil); err != nil {
		t.Fatal(err)
	}
	s[0].Release("x")
	outside := filepath.Join(dir, "target")
	if err := errors.Join(os.Remove(file), os.WriteFile(outside, nil, 0600), os.Symlink("../target", file)); err != nil {
		t.Fatal(err)
	}
	if err := s[1].Acquire(t.Context(), "x", Exclusive, 0, nil); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("locked through a link", err)
	}
	if err := errors.Join(os.Remove(file), os.WriteFile(file, nil, 0600), os.Chmod(file, 0666)); err != nil {
		t.Fatal(err)
	}
	if err := s[1].Acquire(t.Context(), "x", Exclusive, 0, nil); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("others can write this file", err)
	}
}
