package config

import (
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
	return nil
}
