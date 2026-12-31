package config

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
)

// Transformation requests a named rule on one inventory column. A draft
// has an external review reference but no approval hash yet.
type Transformation struct {
	TableID      string `yaml:"table_id" json:"table_id"`
	Column       int    `yaml:"column_ordinal" json:"column_ordinal"`
	Rule         string `yaml:"rule" json:"rule"`
	ApprovalRef  string `yaml:"approval_ref" json:"approval_ref"`
	ApprovalHash string `yaml:"approval_hash,omitempty" json:"approval_hash,omitempty"`
}

var (
	lowerDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
	recordID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
)

// NormalizeTransformations makes the review order immaterial. There is no
// implicit composition, wildcard, SQL expression or table-wide permission.
func (p Policy) NormalizeTransformations() error {
	slices.SortFunc(p.Transformations, func(a, b Transformation) int {
		return cmp.Or(cmp.Compare(a.TableID, b.TableID), cmp.Compare(a.Column, b.Column))
	})
	for i, t := range p.Transformations {
		if !lowerDigest.MatchString(t.TableID) || t.Column < 1 || !recordID.MatchString(t.Rule) ||
			!recordID.MatchString(t.ApprovalRef) || t.ApprovalHash != "" && !lowerDigest.MatchString(t.ApprovalHash) {
			return errors.New("policy.transformations requires table_id, column_ordinal, rule, approval_ref and an optional lowercase approval digest")
		}
		if i > 0 && p.Transformations[i-1].TableID == t.TableID && p.Transformations[i-1].Column == t.Column {
			return errors.New("duplicate transformation for a column")
		}
	}
	return nil
}
