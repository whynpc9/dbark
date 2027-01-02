//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

var plainCreate = regexp.MustCompile(`(?i)^CREATE\s+(FUNCTION|PROCEDURE|TRIGGER)\s+`)

func programKind(u deploy.Unit) string {
	switch u.Kind {
	case inventory.ScalarFunction:
		return sandbox.Function
	case inventory.Procedure:
		return sandbox.Procedure
	case inventory.Trigger:
		return sandbox.Trigger
	}
	return ""
}

// The sandbox has already compiled the exact signed file. Insert only a
// run-specific comment in its header. DM8 preserves this part of the source,
// even though it rewrites the CREATE prefix in USER_SOURCE.
func programSQL(u deploy.Unit, raw []byte, mark string) (string, string, error) {
	if artifact.SHA256(raw) != u.TargetSQLHash || !review.Digest(mark) {
		return "", "", artifact.ErrInvalid
	}
	text := withoutComments(string(raw))
	header := plainCreate.FindStringSubmatch(text)
	kind := programKind(u)
	if len(header) != 2 || kind == "" || !strings.EqualFold(header[1], kind) {
		return "", "", artifact.ErrInvalid
	}
	rest := text[len(header[0]):]
	name := ident(u.Name)
	if !strings.HasPrefix(rest, name) {
		n := strings.IndexAny(rest, "( \t\r\n/-")
		if n <= 0 || !strings.EqualFold(rest[:n], u.Name) {
			return "", "", artifact.ErrInvalid
		}
		name = rest[:n]
	}
	tail := rest[len(name):]
	if len(tail) == 0 || !strings.ContainsAny(tail[:1], "( \t\r\n/-") {
		return "", "", artifact.ErrInvalid
	}
	sent := string(raw[:len(raw)-len(tail)]) + " /*dbark_prog_" + mark + "*/" + tail
	return sent, artifact.SHA256([]byte(afterRoutine(sent, kind))), nil
}

type programStep struct {
	state    string
	hash     string
	physical sql.NullInt64
}

func (m *migration) programStep(ctx context.Context, id string) (programStep, error) {
	expected, err := m.programs.StepHash(id)
	if err != nil {
		return programStep{}, err
	}
	return m.readProgramStep(ctx, id, expected)
}

func (m *migration) readProgramStep(ctx context.Context, id, expected string) (programStep, error) {
	var s programStep
	var run, step string
	err := m.control.QueryRowContext(ctx, `SELECT RUN_ID,STEP_ID,STEP_STATE,EXPECTED_HASH,PHYSICAL_ID FROM DDL_STEPS
		WHERE RUN_ID=? AND STEP_ID=?`, m.owner.RunID, id).Scan(&run, &step, &s.state, &s.hash, &s.physical)
	if errors.Is(err, sql.ErrNoRows) {
		return s, deploy.ErrIncomplete
	}
	if err != nil {
		return s, errors.Join(load.ErrUnknown, err)
	}
	if run != m.owner.RunID || step != id || s.hash != expected {
		return s, artifact.ErrInvalid
	}
	switch s.state {
	case "PENDING", "INTENT":
		if s.physical.Valid {
			return s, artifact.ErrInvalid
		}
	case "EXPECTED":
		if !s.physical.Valid || s.physical.Int64 <= 0 {
			return s, artifact.ErrInvalid
		}
	default:
		return s, artifact.ErrInvalid
	}
	return s, nil
}

// Never infer ownership from a matching name, or even matching user SQL.
// A live object needs the private run mark, exact source, return type,
// signature and dependency set. A published step must retain its identity.
func (m *migration) observeProgram(ctx context.Context, u deploy.Unit, s programStep) (int64, error) {
	return m.observeRoutine(ctx, u, s, m.programs.Statements[u.StableID].SourceHash)
}

func (m *migration) observeRoutine(ctx context.Context, u deploy.Unit, s programStep, sourceHash string) (int64, error) {
	var id int64
	var kind, status string
	err := m.control.QueryRowContext(ctx, `SELECT OBJECT_ID,OBJECT_TYPE,STATUS FROM USER_OBJECTS WHERE OBJECT_NAME=?`, u.Name).Scan(&id, &kind, &status)
	if errors.Is(err, sql.ErrNoRows) {
		if s.state == "EXPECTED" {
			return 0, deploy.ErrConflict
		}
		return 0, nil // absent
	}
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	expected := programKind(u)
	if s.state == "PENDING" || s.state == "" || id <= 0 || expected == "" || kind != strings.ToUpper(expected) || status != "VALID" || s.physical.Valid && s.physical.Int64 != id {
		return 0, deploy.ErrConflict
	}
	r, err := readRoutine(ctx, m.control, sandbox.Physical{Name: u.Name, ID: id, Kind: expected, Valid: true}, sourceHash)
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	hash, err := sandbox.ReadbackHash(r)
	if err != nil || !r.Exists || !r.Valid || !r.SourceStored || hash != u.ReadbackHash || u.Kind == inventory.Trigger && (r.Trigger == nil || !r.Trigger.Enabled) {
		return 0, deploy.ErrConflict
	}
	return id, nil // expected
}

// Compare all spellings, including index and constraint names, before the
// first intent. The name reserved by the data plan is still subject to the
// same collision policy as an ordinary mapped table.
func (m *migration) absentPrograms(ctx context.Context, p deploy.Plan) error {
	names := map[string]bool{}
	for _, u := range p.Units {
		key, err := plan.DM8ProgramKey(u.Name)
		if err != nil {
			return err
		}
		names[key] = true
	}
	rows, err := m.control.QueryContext(ctx, "SELECT OBJECT_NAME FROM USER_OBJECTS")
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
		key, _ := plan.DM8ProgramKey(name)
		if names[key] {
			return deploy.ErrConflict
		}
	}
	if err := rows.Err(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) UsePrograms(p *deploy.Proof) { m.programs = p }

// A prepared proof may precede the first ledger transaction. A plain
// verify must never revoke the data-only READY needed to resume it. Nor
// may a previously finished installation be treated as a partial one.
func (m *migration) requireProgramSteps(ctx context.Context) error {
	for _, id := range m.programs.Plan.DAG {
		step, err := m.programStep(ctx, id)
		if err != nil {
			return err
		}
		if step.state != "EXPECTED" {
			return deploy.ErrIncomplete
		}
	}
	return nil
}

// Retain only the expected hashes and catalog identities for the final
// readback. Verification never needs to run a CREATE statement.
func (m *migration) inspectPrograms(ctx context.Context, p plan.Plan) (map[string]int64, error) {
	steps, err := m.prerequisiteSteps(ctx, p)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		steps[i].create = ""
	}
	m.prerequisites = steps
	return m.programInventory(ctx)
}

// Only a resuming installer may observe a prefix of EXPECTED steps,
// at most one INTENT, then PENDING. Ordinary verification and cleanup must
// independently account for every routine and every step.
func (m *migration) programInventory(ctx context.Context) (map[string]int64, error) {
	if m.programs == nil && len(m.prerequisites) == 0 {
		return nil, nil
	}
	// A trigger on one of our tables could belong to another owner and
	// therefore be absent from USER_OBJECTS. Recheck even on verification
	// or cleanup without the program workspace.
	var foreign int
	if err := m.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM ALL_TRIGGERS
		WHERE TABLE_OWNER=USER AND (OWNER IS NULL OR OWNER<>USER)`).Scan(&foreign); err != nil {
		return nil, errors.Join(load.ErrUnknown, err)
	}
	if foreign != 0 {
		return nil, deploy.ErrConflict
	}
	out := map[string]int64{}
	for _, s := range m.prerequisites {
		step, err := m.readProgramStep(ctx, s.id, s.hash)
		if errors.Is(err, deploy.ErrIncomplete) {
			return nil, artifact.ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		if step.state != "EXPECTED" {
			return nil, artifact.ErrInvalid
		}
		id, err := m.observePrerequisite(ctx, s, step.state, step.physical.Int64)
		if err != nil {
			return nil, err
		}
		out[s.name] = id
	}
	if m.programs == nil {
		return out, nil
	}
	pending := false
	for _, u := range m.programs.Plan.Ordered() {
		s, err := m.programStep(ctx, u.StableID)
		if err != nil {
			return nil, err
		}
		if pending && s.state != "PENDING" || !m.installing && s.state != "EXPECTED" {
			return nil, artifact.ErrInvalid
		}
		pending = s.state != "EXPECTED"
		id, err := m.observeProgram(ctx, u, s)
		if err != nil {
			return nil, err
		}
		if id > 0 {
			out[u.Name] = id
		}
	}
	return out, nil
}
