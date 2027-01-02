package workspace

import (
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// Result requires a stage's own sealed report, never a path chosen by meta.
func (w *Workspace) Result(name string, dst any) error {
	e, ok := w.Evidence[name]
	if !ok || e.Result != ResultFile(name) {
		return artifact.ErrInvalid
	}
	text, err := w.Read(e.Result)
	if err != nil || artifact.Decode(text, dst) != nil {
		return artifact.ErrInvalid
	}
	return nil
}

// Review publishes both private views under the workspace journal.
func (w *Workspace) Review(doc, markdown []byte) error {
	if w.SamplesStale() {
		return ErrStale
	}
	if len(doc) > catalog.MaxBytes || len(markdown) > catalog.MaxBytes {
		return ErrTooLarge
	}
	return w.seal.commit(w.cleanupOrphanSample(map[string][]byte{ReviewFile: doc, ReviewMD: markdown}), w.Meta)
}

// A change observed after approval revokes every gate, even if the file
// is restored later. A fresh lint, compilation, test and decision are due.
func (w *Workspace) persist() error {
	if _, ok := w.Evidence["approve"]; !ok || w.State.Reached(Approved) {
		return w.seal.commit(nil, w.Meta)
	}
	// Leave the old reports sealed as history until the next gate. Revocation
	// itself is a single atomic manifest replacement, even after a crash.
	w.Evidence = map[string]Evidence{}
	return w.seal.commit(nil, w.Meta)
}
