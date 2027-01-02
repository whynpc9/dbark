package plan

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// DeferredTriggerVersion applies only to the optional data-phase deferral.
// A plan without this extension retains the original structure rules.
const DeferredTriggerVersion = 1

type DeferredTriggers struct {
	FormatVersion int               `json:"format_version"`
	Items         []DeferredTrigger `json:"items"`
}

// This is an approved exclusion from data movement, never an approval to
// run the body. prog deploy independently requires the program evidence.
type DeferredTrigger struct {
	StableID          string `json:"stable_id"`
	ParentID          string `json:"parent_id"`
	ParentFingerprint string `json:"parent_fingerprint"`
	DefinitionDigest  string `json:"definition_digest"`
	ExclusionHash     string `json:"exclusion_hash"`
}

func (d *DeferredTriggers) equal(other *DeferredTriggers) bool {
	if d == nil || other == nil {
		return d == other
	}
	return d.FormatVersion == other.FormatVersion && slices.Equal(d.Items, other.Items)
}

// triggerDeferrals consumes the freshly reconstructed scope, including the
// original per-object approvals. SQL Server records both the parent name
// and a parent catalog edge. Require both and the complete child set.
func (c Contract) triggerDeferrals(entries []Entry) *DeferredTriggers {
	if c.FormatVersion < ViewVersion || c.Source.Kind != "sqlserver" || c.Target.Kind != "dm8" || c.Scope == nil ||
		!c.InventoryComplete || len(c.Gaps) > 0 || !slices.Equal(c.Scope.Coverage.Expected, c.Scope.Coverage.Observed) {
		return nil
	}
	if !slices.ContainsFunc(entries, func(e Entry) bool { return e.Kind == "sql_trigger" && e.Decision == Excluded }) {
		return nil
	}
	known := map[string]*Entry{}
	children := map[[2]string][]*Entry{}
	observed := slices.Clone(c.Scope.Coverage.Outside)
	for i := range entries {
		e := &entries[i]
		if e.StableID != e.Key().ID(c.Source) || known[e.StableID] != nil {
			return nil
		}
		known[e.StableID] = e
		observed = append(observed, e.StableID)
		if e.Parent != "" {
			k := [2]string{e.Schema, e.Parent}
			children[k] = append(children[k], e)
		}
	}
	slices.Sort(observed)
	if !slices.Equal(observed, c.Scope.Coverage.Observed) {
		return nil
	}
	var items []DeferredTrigger
	for i := range entries {
		host := &entries[i]
		if host.Kind != "table" && host.Kind != "view" || host.Decision != Auto || host.Exclusion != nil || host.Names == nil ||
			!slices.Contains(host.Features, "dependent_object") {
			continue
		}
		group := children[[2]string{host.Schema, host.Name}]
		var pending []DeferredTrigger
		ok := true
		for _, child := range group {
			if child.Kind != "sql_trigger" {
				// Let the ordinary planner check every constraint, index
				// and default. An excluded or untyped sibling still blocks.
				if host.Kind != "table" || child.Rule == nil || child.Rule.Kind != child.Kind || child.Decision != Auto || child.Exclusion != nil {
					ok = false
				}
				continue
			}
			if !deferMember(child, host, known) {
				ok = false
				break
			}
			pending = append(pending, DeferredTrigger{child.StableID, host.StableID, host.Fingerprint, child.DefinitionDigest, child.Exclusion.Hash})
		}
		if ok {
			items = append(items, pending...)
		}
	}
	if len(items) == 0 {
		return nil
	}
	slices.SortFunc(items, func(a, b DeferredTrigger) int { return strings.Compare(a.StableID, b.StableID) })
	return &DeferredTriggers{DeferredTriggerVersion, items}
}

func deferMember(o, host *Entry, known map[string]*Entry) bool {
	if o.Decision != Excluded || o.Exclusion == nil || !o.Exclusion.Approved || o.Exclusion.ObjectID != o.StableID || o.Exclusion.Ref == "" ||
		o.Rule != nil || len(o.Features) > 0 || o.Names == nil || len(o.DefinitionDigest) != 64 ||
		strings.Trim(o.DefinitionDigest, "0123456789abcdef") != "" || len(o.Bindings) != len(o.Dependencies) {
		return false
	}
	for _, e := range []*Entry{o, host} {
		if digest, err := artifact.Hash(e.Structure); err != nil || digest != e.Fingerprint {
			return false
		}
	}
	parent := false
	for _, b := range o.Bindings {
		if b.Status == "trigger_local" && b.Dependency == (catalog.Dependency{Kind: catalog.TriggerTransition}) {
			continue
		}
		to := known[b.ObjectID]
		if b.Status != "mapped" || to == nil || b.Target != to.TargetName || to.Decision != Auto {
			return false
		}
		switch b.Kind {
		case "parent":
			if parent || to != host || b.Dependency != (catalog.Dependency{Kind: "parent", ObjectID: host.StableID}) {
				return false
			}
			parent = true
		case "expression":
			if to.Kind != "table" && to.Kind != "view" {
				return false
			}
		default:
			return false
		}
	}
	return parent
}

// TriggerDeferred checks one specific edge of an already verified plan.
// No other object kind, name match or operator reason authorizes it.
func (c Contract) TriggerDeferred(id, parent string) bool {
	d := c.DeferredTriggers
	if d == nil || d.FormatVersion != DeferredTriggerVersion || c.Source.Kind != "sqlserver" || c.Target.Kind != "dm8" {
		return false
	}
	i, ok := slices.BinarySearchFunc(d.Items, id, func(v DeferredTrigger, id string) int { return strings.Compare(v.StableID, id) })
	return ok && d.Items[i].ParentID == parent
}

// dataFeatures is used only to render a verified host. Keep inventory
// features, definition digests and the source fingerprint unchanged.
func (c Contract) dataFeatures(o Entry) []string {
	if c.DeferredTriggers != nil && slices.ContainsFunc(c.DeferredTriggers.Items, func(v DeferredTrigger) bool {
		return v.ParentID == o.StableID && c.TriggerDeferred(v.StableID, o.StableID)
	}) {
		return slices.DeleteFunc(slices.Clone(o.Features), func(f string) bool { return f == "dependent_object" })
	}
	return o.Features
}

func (c Contract) dataTable(o Entry) catalog.Object {
	dst := o.Physical()
	dst.Features = c.dataFeatures(o)
	return dst
}
