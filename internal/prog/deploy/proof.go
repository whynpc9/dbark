package deploy

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/review"
)

const (
	ProofVersion  = 1
	ProofFile     = "programs.enc"
	maxProofBytes = 64 << 20
)

// Request comes only from the deployment command. Neither verification nor
// cleanup can execute a statement from the evidence left in a run.
type Request struct {
	Plan     Plan
	Load     func(Unit) ([]byte, error)
	Check    func() error
	Started  func() error
	Observed func(Unit, int64) error
}

// A fresh, unpredictable mark in a comment distinguishes a CREATE whose
// receipt was lost from an unrelated object with the same SQL. Its source
// digest also binds the exact catalog text for subsequent verification.
type Statement struct {
	Mark       string `json:"mark"`
	SourceHash string `json:"stored_source_hash"`
}

type Proof struct {
	FormatVersion int                  `json:"format_version"`
	IdentityHash  string               `json:"identity_hash"`
	Plan          Plan                 `json:"plan"`
	Statements    map[string]Statement `json:"statements"`
}

func (p Plan) Validate(b load.Binding, base plan.Plan) error {
	reconstructed, err := Build(p.Contract, base)
	hash, e := artifact.Hash(p.Contract)
	if err != nil || e != nil || reconstructed.Hash != p.Hash || hash != p.Hash ||
		p.PlanHash != b.PlanHash || p.ProfileHash != b.ProfileID || p.Namespace != b.Namespace || p.TargetIdentity != b.TargetIdentity {
		return artifact.ErrInvalid
	}
	return nil
}

// Ordered returns the checked units in execution order. The stored array
// itself is sorted by stable id, independently of the DAG.
func (p Plan) Ordered() []Unit {
	index := make(map[string]Unit, len(p.Units))
	for _, u := range p.Units {
		index[u.StableID] = u
	}
	out := make([]Unit, len(p.DAG))
	for i, id := range p.DAG {
		out[i] = index[id]
	}
	return out
}

func (p *Proof) validate(b load.Binding, base plan.Plan) error {
	if p.FormatVersion != ProofVersion || p.IdentityHash != b.IdentityHash || p.Plan.Validate(b, base) != nil || len(p.Statements) != len(p.Plan.Units) {
		return artifact.ErrInvalid
	}
	for _, u := range p.Plan.Units {
		s := p.Statements[u.StableID]
		if !review.Digest(s.Mark) || !review.Digest(s.SourceHash) {
			return artifact.ErrInvalid
		}
	}
	return nil
}

func (p *Proof) StepHash(id string) (string, error) {
	s, ok := p.Statements[id]
	if !ok {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash([]string{"dbark/prog/step/v1", p.IdentityHash, p.Plan.Hash, id, s.SourceHash})
}

// Store is called once, with the target lock held, before the PENDING
// transaction. A crash can leave an unused proof but never an unbound DDL.
func (p *Proof) Store(dir, env string, b load.Binding, base plan.Plan) error {
	if err := p.validate(b, base); err != nil {
		return err
	}
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return err
	}
	defer root.Close()
	c, err := artifact.Encryption(env, "prog-deployment", b.RunID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	defer clear(raw)
	if err != nil || len(raw) > maxProofBytes {
		return artifact.ErrInvalid
	}
	tmp := ".dbark-" + rand.Text()
	if err := artifact.WriteNewAt(root, tmp, c.Seal(nil, nil, raw, []byte(b.IdentityHash))); err != nil {
		return err
	}
	defer root.Remove(tmp)
	if _, err := root.Lstat(ProofFile); !errors.Is(err, os.ErrNotExist) {
		return artifact.ErrInvalid
	}
	if err := root.Rename(tmp, ProofFile); err != nil {
		return err
	}
	return artifact.SyncDirectory(root)
}

// Read accepts a missing proof for an ordinary data run. The live inventory
// still rejects even one extra DDL step or function for such a run.
func Read(dir, env string, b load.Binding, base plan.Plan) (*Proof, error) {
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, err := root.Lstat(ProofFile); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	c, err := artifact.Encryption(env, "prog-deployment", b.RunID)
	if err != nil {
		return nil, err
	}
	data, err := artifact.ReadPrivateAt(root, ProofFile, maxProofBytes+int64(c.Overhead()))
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	raw, err := c.Open(nil, nil, data, []byte(b.IdentityHash))
	defer clear(raw)
	var p Proof
	if err != nil || artifact.Decode(raw, &p) != nil || p.validate(b, base) != nil {
		return nil, artifact.ErrInvalid
	}
	return &p, nil
}
