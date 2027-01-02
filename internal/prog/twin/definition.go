package twin

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

// Expected is what production had when it was inspected.
type Expected struct {
	Inventory inventory.Inventory
	// Routines are the object and everything it calls, directly or not.
	Routines []inventory.Object
	Tables   []catalog.Object
	Views    []catalog.Object
}

// anonymous removes the ids, which contain the database identity. A reference
// that names the production database stays different on purpose: the twin
// would leave its own database there.
func anonymous(o inventory.Object) (string, error) {
	o.StableID = ""
	if o.Kind == inventory.Trigger && o.Trigger != nil {
		// The caller checked each parent id against its own database.
		info := *o.Trigger
		info.TableID = ""
		o.Trigger = &info
	}
	o.Dependencies = slices.Clone(o.Dependencies)
	for i := range o.Dependencies {
		o.Dependencies[i].StableID = ""
	}
	slices.SortFunc(o.Dependencies, func(a, b inventory.Dependency) int {
		key := func(d inventory.Dependency) string {
			return strings.Join([]string{d.Server, d.Database, d.Schema, d.Name, d.Kind, d.State}, "\x00")
		}
		return strings.Compare(key(a), key(b))
	})
	return o.Digest()
}

// matches inspects the twin with the code that inspected production.
func matches(ctx context.Context, db *sql.DB, want Expected) error {
	live, err := inventory.Inspect(ctx, db, want.Inventory.Source.Kind, want.Inventory.Source.Schemas)
	if err != nil {
		return err
	}
	if live.Environment != want.Inventory.Environment {
		return ErrDefinition
	}
	for _, o := range want.Routines {
		i := slices.IndexFunc(live.Objects, func(l inventory.Object) bool { return l.Key() == o.Key() })
		if i < 0 {
			return ErrDefinition
		}
		if o.Kind == inventory.Trigger {
			parent, left := want.Inventory.TriggerParent(o)
			other, right := live.TriggerParent(live.Objects[i])
			if !left || !right || parent.Kind != other.Kind || !live.Complete {
				return ErrDefinition
			}
		}
		a, errA := anonymous(o)
		b, errB := anonymous(live.Objects[i])
		if errA != nil || errB != nil || a != b {
			return ErrDefinition
		}
	}
	effects := len(want.Routines) > 0 && (want.Routines[0].Kind == inventory.Procedure || want.Routines[0].Kind == inventory.Trigger)
	return sameTables(ctx, db, slices.Concat(want.Tables, want.Views), effects)
}

func sameTables(ctx context.Context, db *sql.DB, want []catalog.Object, procedure bool) error {
	if len(want) == 0 {
		return nil
	}
	var schemas []string
	for _, o := range want {
		if !slices.Contains(schemas, o.Schema) {
			schemas = append(schemas, o.Schema)
		}
	}
	live, err := catalog.InspectSQLServer(ctx, db, schemas, nil)
	if err != nil {
		return err
	}
	for _, o := range want {
		i := slices.IndexFunc(live.Objects, func(l catalog.Object) bool { return l.Key() == o.Key() })
		if i < 0 || procedure && !slices.Equal(o.PrimaryKey, live.Objects[i].PrimaryKey) {
			return ErrDefinition
		}
		if o.Kind == "view" && (o.DefinitionDigest == "" || live.Objects[i].DefinitionDigest != o.DefinitionDigest) {
			return ErrDefinition
		}
		a, errA := artifact.Hash(shape(o.Columns))
		b, errB := artifact.Hash(shape(live.Objects[i].Columns))
		if errA != nil || errB != nil || a != b {
			return ErrDefinition
		}
	}
	return nil
}

// shape leaves out what the plan may have rewritten, such as defaults. A
// fixture states every value, so they do not take part in a test.
func shape(columns []catalog.Column) []catalog.Column {
	var out []catalog.Column
	for _, c := range columns {
		c.Features = nil
		out = append(out, c)
	}
	return out
}
