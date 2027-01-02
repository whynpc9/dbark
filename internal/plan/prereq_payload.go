package plan

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/bundle"
)

// The approved digest includes the exact plaintext hashes. Keep the
// randomized ciphertext outside that digest, bound to it as AEAD AAD.
// A sealed offline export can then be applied without a prog workspace.
type programs struct {
	sql map[string][]byte
	key []byte
}

func (p Plan) validPrerequisites() bool {
	hasCalls := slices.ContainsFunc(p.Objects, func(o Entry) bool { return o.HasCalls() })
	if (p.FormatVersion == PrereqVersion) != hasCalls {
		return false
	}
	i := slices.Index(p.DAG, "prerequisite_functions")
	if p.Prerequisites == nil {
		return p.PrerequisiteSQL == nil && i < 0
	}
	return hasCalls && len(p.PrerequisiteSQL) > 0 && i > 0 &&
		slices.Index(p.DAG, "namespace_guard") == i-1 && slices.Index(p.DAG, "control_tables") == i+1 &&
		!slices.Contains(p.DAG[i+1:], "prerequisite_functions") && p.CheckPrerequisites(*p.Prerequisites) == nil
}

// Recreate the package-free plan first. Changing an exclusion, a mapping,
// the inventory or the target profile invalidates the signed base.
func rebuildPrerequisites(inv catalog.Inventory, c config.Config, r profile.Report, b bundle.Prerequisites) (Plan, error) {
	base, err := Build(inv, c, r)
	if err != nil || base.PlanHash != b.BasePlanHash || len(r.ProgramRestrictions()) != 0 ||
		b.Authenticate(c.Security.EncryptionKeyEnv) != nil || base.CheckPrerequisites(b) != nil {
		return Plan{}, artifact.ErrInvalid
	}
	next, err := build(inv, c, r, PrereqVersion, buildOptions{deferTriggers: true, prereq: &b})
	if err != nil || !base.DeferredTriggers.equal(next.DeferredTriggers) {
		return Plan{}, artifact.ErrInvalid
	}
	return next, nil
}

func BuildWithPrerequisites(inv catalog.Inventory, c config.Config, r profile.Report, b bundle.Prerequisites, sql map[string][]byte) (Plan, error) {
	p, err := rebuildPrerequisites(inv, c, r, b)
	if err != nil || !bodiesMatch(b, sql) {
		return Plan{}, artifact.ErrInvalid
	}
	aead, err := artifact.Encryption(c.Security.EncryptionKeyEnv, "prerequisite-sql", p.PlanHash)
	if err != nil {
		return Plan{}, err
	}
	raw, err := json.Marshal(sql)
	if err != nil || len(raw) > catalog.MaxBytes {
		return Plan{}, artifact.ErrInvalid
	}
	defer clear(raw)
	p.PrerequisiteSQL = aead.Seal(nil, nil, raw, []byte(p.PlanHash))
	return p, nil
}

func bodiesMatch(b bundle.Prerequisites, sql map[string][]byte) bool {
	if len(b.Units) != len(sql) {
		return false
	}
	for _, u := range b.Units {
		if body := sql[u.StableID]; len(body) == 0 || artifact.SHA256(body) != u.TargetSQLHash {
			return false
		}
	}
	return true
}

// Unlock authenticates the full set before a target connection is used.
func (p *Plan) Unlock(keyEnv string) error {
	p.programs = nil
	if p.Prerequisites == nil {
		if p.PrerequisiteSQL != nil {
			return artifact.ErrInvalid
		}
		return nil
	}
	if p.Prerequisites.Authenticate(keyEnv) != nil {
		return artifact.ErrInvalid
	}
	aead, err := artifact.Encryption(keyEnv, "prerequisite-sql", p.PlanHash)
	if err != nil {
		return err
	}
	raw, err := aead.Open(nil, nil, p.PrerequisiteSQL, []byte(p.PlanHash))
	if err != nil {
		return artifact.ErrInvalid
	}
	defer clear(raw)
	var sql map[string][]byte
	if artifact.Decode(raw, &sql) != nil || !bodiesMatch(*p.Prerequisites, sql) {
		return artifact.ErrInvalid
	}
	key, err := artifact.Secret(keyEnv, "prerequisite-owner", p.PlanHash)
	if err != nil {
		return err
	}
	p.programs = &programs{sql, key}
	return nil
}

// PrerequisiteStatement also binds the private catalog mark to this
// particular migration identity. A fresh run cannot adopt an earlier DDL.
func (p Plan) PrerequisiteStatement(id, owner string) ([]byte, string, error) {
	if owner == "" || p.programs == nil || p.Prerequisites == nil {
		return nil, "", artifact.ErrInvalid
	}
	u, ok := p.Prerequisites.Find(id)
	raw := p.programs.sql[id]
	if !ok || artifact.SHA256(raw) != u.TargetSQLHash {
		return nil, "", artifact.ErrInvalid
	}
	m := hmac.New(sha256.New, p.programs.key)
	m.Write([]byte(owner))
	m.Write([]byte(id))
	return slices.Clone(raw), hex.EncodeToString(m.Sum(nil)), nil
}
