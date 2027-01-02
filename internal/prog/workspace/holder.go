package workspace

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

// Holder names the one agent that works on an object. It lasts until it is
// released, also across processes and crashes. It only coordinates: nothing
// stops a process that ignores it, and no gate looks at it.
type Holder struct {
	// ClaimID is public and derived from the token, which only the claiming
	// agent got to see.
	ClaimID   string    `json:"claim_id"`
	Name      string    `json:"name"`
	Host      string    `json:"host"`
	ClaimedAt time.Time `json:"claimed_at"`
}

// NewHolder returns the record and the token that proves it.
func NewHolder(name, host string) (Holder, string) {
	token := rand.Text()
	return Holder{ClaimID: ClaimID(token), Name: name, Host: host, ClaimedAt: time.Now().UTC().Truncate(time.Second)}, token
}

const claimIDLen = 16

func ClaimID(token string) string {
	return artifact.SHA256([]byte("dbark claim " + token))[:claimIDLen]
}

// Status includes the public ID in a suggested release command. Check the
// exact alphabet even when reading a claim that another process wrote.
func validClaimID(id string) bool {
	return len(id) == claimIDLen && strings.Trim(id, "0123456789abcdef") == ""
}

// ClaimedError is the answer to everybody except the holder.
type ClaimedError struct{ Holder Holder }

func (e *ClaimedError) Error() string {
	h := e.Holder
	return fmt.Sprintf("another agent holds this object: claim %s, name %q, host %q, since %s", h.ClaimID, h.Name, h.Host, h.ClaimedAt.Format(time.RFC3339))
}

// ErrNotHeld tells an agent that its claim was released meanwhile.
var ErrNotHeld = errors.New("no such claim is active on this object. Do not continue with it, run prog next")

// Holder returns nil for a free object.
func (w *Workspace) Holder() *Holder { return w.seal.Holder }

// Admit checks a token. Without a token only a free object is admitted, and
// with one only the object that it was issued for.
func (w *Workspace) Admit(token string) error {
	h := w.seal.Holder
	switch {
	case h == nil && token != "":
		return ErrNotHeld
	case h != nil && ClaimID(token) != h.ClaimID:
		return &ClaimedError{*h}
	}
	return nil
}

// Holder is the best effort answer for an object whose files do not check
// out. It is nil if even the manifest cannot be read.
func (r *Root) Holder(id string) *Holder {
	w, err := r.open(id)
	if err != nil {
		return nil
	}
	defer w.Close()
	return w.seal.Holder
}

// Claim and Release need the workspace lock. They touch nothing but the
// holder, so a stored state stays exactly as it was.
func (w *Workspace) Claim(h Holder) error {
	if w.seal.Holder != nil {
		return &ClaimedError{*w.seal.Holder}
	}
	if !validClaimID(h.ClaimID) {
		return artifact.ErrInvalid
	}
	return w.hold(&h)
}

func (w *Workspace) hold(h *Holder) error {
	m := w.seal.manifest
	if m.FormatVersion < 2 {
		m.FormatVersion = 2
	}
	m.Holder = h
	return w.seal.publish(&m)
}

// Release ends one specific claim. It works without a triage, and refuses
// if somebody else has claimed the object since the caller looked.
func (r *Root) Release(id, claimID string) (Holder, error) {
	w, err := r.open(id)
	if err != nil {
		return Holder{}, err
	}
	defer w.Close()
	h := w.seal.Holder
	if h == nil {
		return Holder{}, ErrNotHeld
	}
	if h.ClaimID != claimID {
		return Holder{}, &ClaimedError{*h}
	}
	return *h, w.hold(nil)
}
