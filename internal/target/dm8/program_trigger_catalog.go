//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

// USER_OBJECTS.STATUS is VALID even when the trigger is disabled. USER_TRIGGERS
// records the activation flag and the binding independently of the stored text.
func triggerDetails(ctx context.Context, conn *sql.Conn, name string) (*sandbox.TriggerDetails, error) {
	var d sandbox.TriggerDetails
	var typ, kind, events, active string
	err := conn.QueryRowContext(ctx, `SELECT TABLE_NAME,BASE_OBJECT_TYPE,TRIGGERING_TYPE,TRIGGERING_EVENT,STATUS
		FROM USER_TRIGGERS WHERE TABLE_OWNER=USER AND TRIGGER_NAME=?`, name).Scan(&d.Table, &kind, &typ, &events, &active)
	if err != nil {
		return nil, err
	}
	d.Kind = strings.ToLower(kind)
	if active != "Y" && active != "N" {
		return nil, artifact.ErrInvalid
	}
	d.Enabled = active == "Y"
	switch typ {
	case "AFTER STMT":
		d.Timing, d.Level = "after", "statement"
	case "AFTER ROW":
		d.Timing, d.Level = "after", "row"
	case "INSTEAD OF ROW":
		d.Timing, d.Level = "instead_of", "row"
	default:
		return nil, artifact.ErrInvalid
	}
	d.Events = strings.Split(strings.ToLower(events), " or ")
	slices.Sort(d.Events)
	for i, ev := range d.Events {
		if ev != "insert" && ev != "delete" && ev != "update" || i > 0 && ev == d.Events[i-1] {
			return nil, artifact.ErrInvalid
		}
	}
	return &d, nil
}
