package config

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type ViewColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type ViewApproval struct {
	ID           string       `json:"view_id"`
	SourceDigest string       `json:"source_definition_sha256"`
	Grammar      string       `json:"grammar"`
	Target       string       `json:"target"`
	Dependencies []string     `json:"dependencies"`
	Columns      []ViewColumn `json:"columns"`
	Ref          string       `json:"approval_ref"`
	Reason       string       `json:"reason"`
	TestRecord   string       `json:"test_record"`
}

type ViewOverride struct {
	File       string                   `yaml:"file" json:"-"`
	SHA256     string                   `yaml:"sha256" json:"sha256"`
	Approval   ViewApproval             `yaml:"-" json:"approval"`
	Definition sqlsyntax.ViewDefinition `yaml:"-" json:"definition"`
}

func (o ViewOverride) Valid() bool {
	a := o.Approval
	if !lowerDigest.MatchString(o.SHA256) || !lowerDigest.MatchString(a.ID) || !lowerDigest.MatchString(a.SourceDigest) ||
		a.Grammar != sqlsyntax.Grammar || strings.TrimSpace(a.Target) == "" || a.Dependencies == nil || len(a.Columns) == 0 ||
		!recordID.MatchString(a.Ref) || !recordID.MatchString(a.TestRecord) || len(a.Reason) > 512 || strings.TrimSpace(a.Reason) == "" || strings.ContainsFunc(a.Reason, unicode.IsControl) {
		return false
	}
	for i, id := range a.Dependencies {
		if !lowerDigest.MatchString(id) || i > 0 && a.Dependencies[i-1] >= id {
			return false
		}
	}
	for _, col := range a.Columns {
		if col.Name == "" || col.Type == "" {
			return false
		}
	}
	// The portable SELECT grammar has double-quoted identifiers and ||.
	// This is a syntax check. Planning binds each name to a mapped object.
	q := o.Definition.Query(sqlsyntax.PostgreSQL)
	return q != nil && len(q.Name) == 0
}

func (p *Policy) loadOverrides(dir string) error {
	invalid := errors.New("invalid or changed policy.view_overrides file or approval")
	var total int64
	for i := range p.ViewOverrides {
		o := &p.ViewOverrides[i]
		if total >= 8<<20 {
			return invalid
		}
		path := o.File
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		var doc struct {
			ViewApproval
			SQL string `json:"sql"`
		}
		b, err := artifact.ReadFile(path, min(1<<20, (8<<20)-total))
		if err != nil || artifact.SHA256(b) != o.SHA256 || artifact.Decode(b, &doc) != nil {
			return invalid
		}
		total += int64(len(b))
		o.Approval = doc.ViewApproval
		slices.Sort(o.Approval.Dependencies)
		o.Definition = sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, ID: doc.ID, SQL: doc.SQL})
		if !o.Valid() {
			return invalid
		}
	}
	slices.SortFunc(p.ViewOverrides, func(a, b ViewOverride) int { return strings.Compare(a.Approval.ID, b.Approval.ID) })
	for i := 1; i < len(p.ViewOverrides); i++ {
		if p.ViewOverrides[i-1].Approval.ID == p.ViewOverrides[i].Approval.ID {
			return invalid
		}
	}
	return nil
}
