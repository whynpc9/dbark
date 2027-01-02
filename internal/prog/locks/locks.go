// Package locks keeps two dbark processes from writing the same files, or
// using the same sandbox, at the same moment. The operating system drops a
// lock when its process ends, so a crash leaves nothing behind.
//
// Locks only coordinate. What an object is worth follows from hashes and
// approvals, and no lock is ever an input of them.
package locks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/operation"
)

// Dir lies in the prog directory. Its files are empty and are never removed:
// a removed file could be locked by one process and recreated by another.
const Dir = "locks"

// Commands wait for these locks in order, with workspaces (named by stable_id)
// last. The queue's final check can only try Sandbox with a zero timeout.
const (
	Sandbox = "sandbox"
	gate    = "gate"
	Root    = "root"
	Queue   = "queue"
)

type Mode int

const (
	Shared Mode = iota
	Exclusive
)

// ErrUnsupported stops a command instead of running it without a lock.
var ErrUnsupported = errors.New("this file system does not provide working file locks. Keep the prog directory on a local disk")

// BusyError means that another process kept the lock for the whole wait.
type BusyError struct{ Name string }

func (e *BusyError) Error() string {
	what := "workspace " + e.Name
	switch e.Name {
	case Sandbox, Queue:
		what = e.Name
	case Root, gate:
		what = "prog directory"
	}
	return "busy: another dbark command is using the " + what + ". Run the command again, or wait longer with --wait"
}

var errHeld = errors.New("lock is held")

type held struct {
	file *os.File
	mode Mode
}

// Set holds the locks of one command.
type Set struct {
	root *os.Root
	held map[string]held
}

// Open prepares the lock directory below a checked prog directory.
func Open(prog *os.Root) (*Set, error) {
	if err := prog.Mkdir(Dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	st, err := prog.Lstat(Dir)
	if err != nil || !st.IsDir() {
		return nil, artifact.ErrInvalid
	}
	root, err := prog.OpenRoot(Dir)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	if now, err := root.Stat("."); err != nil || !os.SameFile(st, now) {
		root.Close()
		return nil, artifact.ErrInvalid
	}
	return &Set{root: root, held: map[string]held{}}, nil
}

// Of reports whether the locks belong to this prog directory.
func (s *Set) Of(prog *os.Root) bool {
	a, errA := s.root.Stat(".")
	b, errB := prog.Stat(Dir)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// Close releases everything.
func (s *Set) Close() error {
	for name := range s.held {
		s.Release(name)
	}
	return s.root.Close()
}

func (s *Set) Release(name string) {
	if h, ok := s.held[name]; ok {
		h.file.Close()
		delete(s.held, name)
	}
}

// Acquire waits up to the given time. A lock that this set already holds is
// kept. Waiting is called once, before the first pause.
func (s *Set) Acquire(ctx context.Context, name string, mode Mode, wait time.Duration, waiting func()) error {
	return s.until(ctx, name, mode, time.Now().Add(wait), &waiting)
}

// AcquireRoot queues behind a writer that is already waiting. Otherwise
// overlapping readers could keep it out forever.
func (s *Set) AcquireRoot(ctx context.Context, mode Mode, wait time.Duration, waiting func()) error {
	if h, ok := s.held[Root]; ok && h.mode >= mode {
		return nil
	}
	deadline := time.Now().Add(wait)
	if err := s.until(ctx, gate, mode, deadline, &waiting); err != nil {
		return err
	}
	defer s.Release(gate)
	return s.until(ctx, Root, mode, deadline, &waiting)
}

func (s *Set) until(ctx context.Context, name string, mode Mode, deadline time.Time, waiting *func()) error {
	if h, ok := s.held[name]; ok {
		if h.mode < mode {
			return fmt.Errorf("lock %s cannot be upgraded", name)
		}
		return nil
	}
	for pause := 5 * time.Millisecond; ; pause = min(2*pause, 200*time.Millisecond) {
		f, err := s.try(name, mode)
		if err == nil {
			s.held[name] = held{f, mode}
			return nil
		}
		if !errors.Is(err, errHeld) {
			return err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return &BusyError{name}
		}
		if *waiting != nil {
			(*waiting)()
			*waiting = nil
		}
		select {
		case <-time.After(min(pause, left)):
		case <-ctx.Done():
			return ctx.Err()
		case <-operation.Stopping(ctx):
			return operation.ErrStopping
		}
	}
}

func (s *Set) try(name string, mode Mode) (*os.File, error) {
	file := name + ".lock"
	f, err := s.root.OpenFile(file, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	err = lock(f, mode)
	if err == nil {
		err = s.confirm(f, file)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// confirm makes sure that the lock means something: the name still leads to
// this file, and a second handle is refused. Some network and shared file
// systems accept every lock without enforcing any.
func (s *Set) confirm(f *os.File, file string) error {
	st, err := s.root.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return errHeld // somebody removed it. Try again with a new one
	}
	now, err2 := f.Stat()
	if err != nil || err2 != nil || !st.Mode().IsRegular() {
		return artifact.ErrInvalid
	}
	if !os.SameFile(st, now) {
		return errHeld
	}
	if !artifact.Restricted(f, now) {
		return artifact.ErrInvalid
	}
	second, err := s.root.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer second.Close()
	return enforced(lock(second, Exclusive))
}

func enforced(second error) error {
	if errors.Is(second, errHeld) {
		return nil
	}
	return ErrUnsupported
}
