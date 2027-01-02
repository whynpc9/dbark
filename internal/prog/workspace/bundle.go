package workspace

import (
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

func (r *Root) SaveBundle(data []byte) error {
	if len(data) == 0 || len(data) > catalog.MaxBytes {
		return ErrTooLarge
	}
	return r.seal.commit(map[string][]byte{BundleFile: data}, r.data)
}

func (r *Root) Bundle() ([]byte, error) {
	raw, err := r.seal.read(BundleFile)
	if err != nil || artifact.SHA256(raw) != r.seal.Files[BundleFile] {
		return nil, artifact.ErrInvalid
	}
	return raw, nil
}

func (r *Root) SaveReport(data []byte) error {
	if len(data) == 0 || len(data) > catalog.MaxBytes {
		return ErrTooLarge
	}
	return r.seal.commit(map[string][]byte{ReportFile: data}, r.data)
}

// Recheck starts a new deployment attempt. It does not delete an earlier
// report, but neither may that report keep an interrupted attempt green.
func (w *Workspace) Recheck(in Inputs) error {
	delete(w.Evidence, "deploy")
	delete(w.Evidence, "verify")
	return w.Refresh(in)
}
