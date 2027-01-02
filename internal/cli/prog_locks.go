package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const (
	defaultWait = time.Minute
	maxWait     = 10 * time.Minute
)

// progLocks is the part of a call that coordinates with other processes.
// prog releases everything when the command returns.
type progLocks struct {
	locks   *locks.Set
	wait    time.Duration
	claim   string
	passive bool // the command does no agent work, so claims do not stop it
	creates bool // the command may create the prog directory
	usageOf func(string) string
}

func (c *progCall) lockFlags() {
	c.flags.DurationVar(&c.wait, "wait", defaultWait, "how long to wait for another dbark command")
	c.flags.StringVar(&c.claim, "claim", "", "token printed by prog next")
}

func (c *progCall) unlock() {
	if c.locks != nil {
		c.locks.Close()
	}
}

// lockSet opens the lock files of an existing run. It leaves any other
// directory alone, except for inspect, which starts a run.
func (c *progCall) lockSet() error {
	if c.locks != nil {
		return nil
	}
	if _, err := os.Lstat(c.dir); errors.Is(err, os.ErrNotExist) && !c.creates {
		return workspace.ErrNotInspected
	}
	root, err := artifact.PrivateRoot(c.dir, c.creates)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer root.Close()
	if _, err := root.Lstat(workspace.RootFile); errors.Is(err, os.ErrNotExist) && !c.creates {
		return workspace.ErrNotInspected
	}
	c.locks, err = locks.Open(root)
	return err
}

func (c *progCall) waiting() { fmt.Fprintln(c.stderr, "waiting for another dbark command") }

func (c *progCall) lock(name string, mode locks.Mode) error {
	if err := c.lockSet(); err != nil {
		return err
	}
	return c.locks.Acquire(c.ctx, name, mode, c.wait, c.waiting)
}

func (c *progCall) lockRoot(mode locks.Mode) error {
	if err := c.lockSet(); err != nil {
		return err
	}
	return c.locks.AcquireRoot(c.ctx, mode, c.wait, c.waiting)
}

// openRoot is the only way for a command to open the prog directory. Shared
// is for commands that work on single objects, exclusive for those that
// replace files at the top.
func (c *progCall) openRoot(mode locks.Mode) (*workspace.Root, error) {
	if err := c.lockRoot(mode); err != nil {
		return nil, err
	}
	root, err := workspace.Open(c.dir)
	if err == nil && !c.locks.Of(root.FS()) {
		root.Close()
		err = artifact.ErrInvalid
	}
	return root, err
}

// refused reports answers that say nothing about the object itself: somebody
// else is at work. Busy passes by itself, a claim does not.
func (c *progCall) refused(err error) (int, bool) {
	var busy *locks.BusyError
	var claimed *workspace.ClaimedError
	r := struct {
		Status   string            `json:"status"`
		Resource string            `json:"resource,omitempty"`
		Holder   *workspace.Holder `json:"holder,omitempty"`
	}{}
	code := Blocked
	switch {
	case errors.As(err, &busy):
		r.Status, r.Resource, code = "busy", busy.Name, Recoverable
	case errors.As(err, &claimed):
		r.Status, r.Holder = "claimed_by_other", &claimed.Holder
	case errors.Is(err, workspace.ErrNotHeld):
		r.Status = "claim_not_active"
	case errors.Is(err, locks.ErrUnsupported):
		r.Status, err = "locks_not_supported", locks.ErrUnsupported
	case errors.Is(err, operation.ErrStopping):
		return Recoverable, true // interruptible has already explained it
	default:
		return 0, false
	}
	fmt.Fprintln(c.stderr, err)
	if c.json {
		return c.emit(r, "", code), true
	}
	return code, true
}
