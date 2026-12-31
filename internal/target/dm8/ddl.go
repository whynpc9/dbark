//go:build dm8

package dm8

import (
	"context"
	"errors"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
)

// CREATE runs under a private, run-specific name. Seal the new object ID
// before publishing the approved name. A lost RENAME response is then
// distinguishable from an unrelated, structurally identical object.
type creation struct {
	kind, name, private, id, hash string
	create, rename                string
}

func (m *migration) creation(kind, name, id, ddl string) (creation, error) {
	return m.objectCreation(kind, name, id, ddl, "")
}

func (m *migration) objectCreation(kind, name, id, ddl, parent string) (creation, error) {
	d := creation{kind: kind, name: name, id: id, hash: artifact.SHA256([]byte(ddl))}
	sum, err := artifact.Hash([]string{m.owner.RunID, id, d.hash})
	if err != nil {
		return d, err
	}
	d.private = "DBK_" + strings.ToUpper(sum[:32])
	prefix := "CREATE " + kind + " "
	rename := "ALTER " + kind + " "
	object := quoteColumn(m.id.Namespace) + "." + quoteColumn(name)
	switch kind {
	case "INDEX":
		if strings.HasPrefix(ddl, "CREATE UNIQUE ") {
			prefix = "CREATE UNIQUE INDEX "
		}
		object = quoteColumn(name)
	case "TABLE":
		if strings.HasPrefix(ddl, "CREATE TABLE "+name+" (") {
			// Only the five built-in control declarations are unqualified.
			object = name
		}
	case "SEQUENCE":
	case "CONSTRAINT":
		if parent == "" {
			return d, artifact.ErrInvalid
		}
		prefix = "ALTER TABLE " + parent + " ADD CONSTRAINT "
		rename = "ALTER TABLE " + parent + " RENAME CONSTRAINT "
		object = quoteColumn(name)
	default:
		return d, artifact.ErrInvalid
	}
	tail, ok := strings.CutPrefix(ddl, prefix+object+" ")
	if !ok || name == d.private {
		return d, artifact.ErrInvalid
	}
	d.create = prefix + quoteColumn(d.private) + " " + strings.TrimSuffix(tail, ";\n")
	d.rename = rename + quoteColumn(d.private) + " RENAME TO " + quoteColumn(name)
	if kind == "CONSTRAINT" {
		d.rename = rename + quoteColumn(d.private) + " TO " + quoteColumn(name)
	}
	return d, nil
}

type ddlOutcome string

const (
	absent      ddlOutcome = "absent"
	expected    ddlOutcome = "expected"
	conflicting ddlOutcome = "conflicting"
	unknown     ddlOutcome = "unknown"
)

type located struct {
	name     string
	physical int64
}

// Before the ID has been recorded only the private CREATE can be ours.
// Once recorded, absence (even under both names) is a conflict.
func (d creation) classify(found []located, physical int64, published bool) ddlOutcome {
	if len(found) == 0 && physical == 0 && !published {
		return absent
	}
	if len(found) != 1 || found[0].physical <= 0 {
		return conflicting
	}
	o := found[0]
	if physical == 0 && o.name != d.private || physical != 0 && physical != o.physical ||
		published && (o.name != d.name || physical == 0) {
		return conflicting
	}
	return expected
}

type confirmObject func(name string, physical int64) error

func (m *migration) locate(ctx context.Context, d creation, physical int64, published bool, confirm confirmObject) (located, ddlOutcome, error) {
	var zero located
	rows, err := m.control.QueryContext(ctx, `SELECT OBJECT_NAME,OBJECT_ID,STATUS FROM USER_OBJECTS
		WHERE OBJECT_TYPE=? AND OBJECT_NAME IN (?,?)`, d.kind, d.private, d.name)
	if err != nil {
		return zero, unknown, errors.Join(load.ErrUnknown, err)
	}
	defer rows.Close()
	var found []located
	for rows.Next() {
		var o located
		var status string
		if err := rows.Scan(&o.name, &o.physical, &status); err != nil {
			return zero, unknown, errors.Join(load.ErrUnknown, err)
		}
		if status != "VALID" || o.name != d.name && o.name != d.private {
			return zero, conflicting, artifact.ErrInvalid
		}
		found = append(found, o)
	}
	if err := rows.Err(); err != nil {
		return zero, unknown, errors.Join(load.ErrUnknown, err)
	}
	switch d.classify(found, physical, published) {
	case absent:
		return zero, absent, nil
	case conflicting:
		return zero, conflicting, artifact.ErrInvalid
	}
	o := found[0]
	if err := confirm(o.name, o.physical); err != nil {
		if errors.Is(err, artifact.ErrInvalid) {
			return zero, conflicting, err
		}
		return zero, unknown, errors.Join(load.ErrUnknown, err)
	}
	return o, expected, nil
}

// An intent must be durable before entry. Never retry an ambiguous DDL in
// this attempt. Read the catalog even if the driver returned an error.
func (m *migration) publish(ctx context.Context, d creation, physical int64, published bool, confirm confirmObject,
	anchor func(int64) error, freeze func() error) (int64, error) {
	current, state, err := m.locate(ctx, d, physical, published, confirm)
	if err != nil {
		return 0, err
	}
	execute := func(stmt string, rename bool) error {
		if err := freeze(); err != nil {
			return err
		}
		if err := m.Check(ctx); err != nil {
			return err
		}
		ddlCheckpoint(d, rename, false)
		_, execErr := m.control.ExecContext(ctx, stmt)
		ddlCheckpoint(d, rename, true)
		if err := m.Check(ctx); err != nil {
			return err
		}
		current, state, err = m.locate(ctx, d, physical, rename, confirm)
		if err != nil {
			return err
		}
		if state != expected || execErr != nil {
			return errors.Join(load.ErrUnknown, execErr)
		}
		return nil
	}
	if state == absent {
		if err := execute(d.create, false); err != nil {
			return 0, err
		}
	}
	if physical == 0 {
		physical = current.physical
		if err := anchor(physical); err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
	}
	if current.name == d.private {
		if err := execute(d.rename, true); err != nil {
			return 0, err
		}
	}
	return physical, nil
}
