// Package structure describes relational semantics independently of catalog
// row order, system-generated names, execution phases and SQL spelling.
package structure

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
)

const (
	Unique          = "unique_constraint"
	Index           = "index"
	Foreign         = "foreign_key_constraint"
	Check           = "check_constraint"
	Default         = "default_constraint"
	Generated       = "generated"
	Primary         = "primary_key"
	Distinct        = "nulls_distinct"
	NotDistinct     = "nulls_not_distinct"
	AllNullDistinct = "all_null_distinct"
)

type Key struct {
	Name       string `json:"name"`
	Descending bool   `json:"descending,omitempty"`
}

// Rule uses ordered keys and an ordered referenced key. Included columns
// form an unordered set. Actions are explicit even for NO ACTION.
type Rule struct {
	Kind              string        `json:"kind"`
	Keys              []Key         `json:"keys,omitempty"`
	Include           []string      `json:"include,omitempty"`
	Unique            bool          `json:"unique,omitempty"`
	Nulls             string        `json:"null_comparison,omitempty"`
	Method            string        `json:"method,omitempty"`
	Filter            bool          `json:"filtered,omitempty"`
	IgnoreDuplicate   bool          `json:"ignore_duplicate,omitempty"`
	Disabled          bool          `json:"disabled,omitempty"`
	Untrusted         bool          `json:"untrusted,omitempty"`
	NotForReplication bool          `json:"not_for_replication,omitempty"`
	Deferrable        bool          `json:"deferrable,omitempty"`
	Deferred          bool          `json:"initially_deferred,omitempty"`
	Reference         *Reference    `json:"reference,omitempty"`
	Column            string        `json:"column,omitempty"`
	Expression        *Expr         `json:"expression,omitempty"`
	Sequence          *SequenceName `json:"sequence,omitempty"`
	Rejected          string        `json:"rejected,omitempty"`
	RejectedHash      string        `json:"rejected_hash,omitempty"`
	Persisted         bool          `json:"persisted,omitempty"`
	Deterministic     bool          `json:"deterministic,omitempty"`
	Precise           bool          `json:"precise,omitempty"`
}

type SequenceName struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

func (s SequenceName) SQL() string {
	return Quote(s.Schema) + "." + Quote(s.Name) + ".NEXTVAL"
}

type Reference struct {
	Schema  string   `json:"schema"`
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Match   string   `json:"match"`
	Delete  string   `json:"on_delete"`
	Update  string   `json:"on_update"`
}

func (d Rule) Fingerprint() string {
	d.Include = slices.Clone(d.Include)
	slices.Sort(d.Include)
	h, _ := artifact.Hash(d)
	return h
}

func Quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func KeySQL(keys []Key) string {
	cols := make([]string, len(keys))
	for i, k := range keys {
		cols[i] = Quote(k.Name)
		if k.Descending {
			cols[i] += " DESC"
		}
	}
	return strings.Join(cols, ",")
}

func ColumnSQL(names []string) string {
	cols := make([]string, len(names))
	for i, n := range names {
		cols[i] = Quote(n)
	}
	return strings.Join(cols, ",")
}
