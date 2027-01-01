package config

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/whynpc9/dbark/internal/catalog"
)

// Every entry maps one schema to the enclosing target.namespace.
type SchemaMapping struct {
	Source string `yaml:"source" json:"source"`
	Prefix string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
}

type Approval struct {
	Ref  string `yaml:"approval_ref" json:"approval_ref"`
	Hash string `yaml:"approval_hash,omitempty" json:"approval_hash,omitempty"`
}

func (a Approval) valid() bool {
	return recordID.MatchString(a.Ref) && (a.Hash == "" || lowerDigest.MatchString(a.Hash))
}

type Exclusion struct {
	ObjectID string `yaml:"object_id" json:"object_id"`
	Reason   string `yaml:"reason" json:"reason"`
	Approval `yaml:",inline"`
}

type StructureApproval struct {
	ObjectID string `yaml:"object_id" json:"object_id"`
	Column   int    `yaml:"column_ordinal,omitempty" json:"column_ordinal,omitempty"`
	Action   string `yaml:"action" json:"action"`
	Approval `yaml:",inline"`
}

func (c Config) NormalizeScope() error {
	if catalog.NormalizeKeys(c.Source.ExpectedObjects) != nil {
		return errors.New("source.expected_objects requires unique schema, kind, parent and name identities")
	}
	mappings := c.Target.SchemaMappings
	slices.SortFunc(mappings, func(a, b SchemaMapping) int { return strings.Compare(a.Source, b.Source) })
	for i, m := range mappings {
		if strings.TrimSpace(m.Source) == "" || i > 0 && mappings[i-1].Source == m.Source ||
			strings.ContainsFunc(m.Prefix, unicode.IsControl) || strings.TrimSpace(m.Prefix) != m.Prefix || len(m.Prefix) > 128 {
			return errors.New("invalid or duplicate target.schema_mappings")
		}
	}
	if a := c.Policy.PrefixApproval; a != nil && !a.valid() {
		return errors.New("invalid policy.prefix_approval")
	}
	exclusions := c.Policy.Exclusions
	slices.SortFunc(exclusions, func(a, b Exclusion) int { return strings.Compare(a.ObjectID, b.ObjectID) })
	for i, e := range exclusions {
		if !lowerDigest.MatchString(e.ObjectID) || i > 0 && exclusions[i-1].ObjectID == e.ObjectID ||
			strings.TrimSpace(e.Reason) == "" || strings.ContainsFunc(e.Reason, unicode.IsControl) || len(e.Reason) > 512 || !e.valid() {
			return errors.New("policy.exclusions requires unique object_id, reason and approval_ref with an optional approval digest")
		}
	}
	changes := c.Policy.StructureApprovals
	slices.SortFunc(changes, func(a, b StructureApproval) int {
		return cmp.Or(strings.Compare(a.ObjectID, b.ObjectID), cmp.Compare(a.Column, b.Column))
	})
	for i, a := range changes {
		column := a.Action == "materialize" || a.Action == "virtualize" || a.Action == "reseed_identity" || a.Action == "remap_numeric"
		if !a.valid() || !lowerDigest.MatchString(a.ObjectID) || a.Column < 0 || column != (a.Column > 0) ||
			!column && a.Action != "accept_nulls" && a.Action != "validate" && a.Action != "disable_cache" && a.Action != "flatten_hierarchy" ||
			i > 0 && changes[i-1].ObjectID == a.ObjectID && changes[i-1].Column == a.Column {
			return errors.New("invalid or duplicate policy.structure_approvals object, column, action or approval")
		}
	}
	return nil
}
