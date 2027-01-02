package inventory

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

var sqlServerKinds = map[string]string{
	"P": Procedure, "FN": ScalarFunction, "TF": TableFunction, "IF": InlineTableFunction, "TR": Trigger, "SN": Synonym,
	"PC": CLR, "FS": CLR, "FT": CLR, "TA": CLR, "AF": CLR, "X": ExtendedProcedure,
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type reader struct {
	Snapshot
	conn    queryer
	names   names
	objects map[int]*Object // by object_id. Jobs have no id here
	outline map[int]*outline.Outline
	text    map[string]string
}

// inspectSQLServer only runs fixed catalog queries on one connection.
func inspectSQLServer(ctx context.Context, db *sql.DB, schemas []string) (Result, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	return inspectOn(ctx, conn, schemas)
}

// InspectSQLServerTx reads the catalog on the exact transaction about to call
// a function. A separate connection could reach a different database.
func InspectSQLServerTx(ctx context.Context, tx *sql.Tx, schemas []string) (Result, error) {
	return inspectOn(ctx, tx, schemas)
}

func inspectOn(ctx context.Context, conn queryer, schemas []string) (Result, error) {
	r := reader{conn: conn, objects: map[int]*Object{}, outline: map[int]*outline.Outline{}, text: map[string]string{}}
	r.Source = catalog.Source{Kind: "sqlserver", Schemas: slices.Clone(schemas)}
	var server string
	var major, visible, denied int
	err := conn.QueryRowContext(ctx, environmentSQL).Scan(&server, &r.Source.Database, &r.Source.ProductVersion, &major, &visible, &denied,
		&r.Environment.CompatibilityLevel, &r.Environment.Collation, &r.Environment.RecursiveTriggers, &r.Environment.SnapshotReads, &r.Environment.NestedTriggers)
	if err != nil {
		return Result{}, err
	}
	if server == "" || major < 16 {
		return Result{}, errors.New("requires SQL Server 2022 catalog")
	}
	r.Source.ServerFingerprint = artifact.SHA256([]byte(server))
	if visible != 1 {
		r.gap(r.Source.Database, "view_definition")
	}
	if denied != 0 {
		r.gap(r.Source.Database, "definition_denied")
	}
	for _, step := range []func(context.Context) error{r.readNames, r.readModules, r.readParameters, r.readColumns, r.readTriggers, r.readDependencies, r.readJobs} {
		if err := step(ctx); err != nil {
			return Result{}, err
		}
	}
	for id, o := range r.objects {
		r.describe(o, r.outline[id])
		r.Objects = append(r.Objects, *o)
	}
	inv, err := Seal(r.Snapshot)
	return Result{Inventory: inv, text: r.text}, err
}

func (r *reader) gap(scope, reason string) {
	r.Gaps = append(r.Gaps, catalog.Gap{Scope: scope, Reason: reason})
}

func (r *reader) each(ctx context.Context, query string, read func(*sql.Rows) error, args ...any) error {
	rows, err := r.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// readNames lists every local object, also outside the selected schemas, so
// that references across schemas resolve to the ids of the migration plan.
func (r *reader) readNames(ctx context.Context) error {
	r.names = names{source: r.Source, fold: !strings.Contains(r.Environment.Collation, "_CS") && !strings.Contains(r.Environment.Collation, "_BIN"),
		byID: map[int]catalog.Key{}, byName: map[string][]catalog.Key{}, types: map[string]catalog.Key{}}
	return r.each(ctx, namesSQL, func(rows *sql.Rows) error {
		var id int
		var k catalog.Key
		if err := rows.Scan(&id, &k.Schema, &k.Name, &k.Parent, &k.Kind); err != nil {
			return err
		}
		r.names.add(id, k)
		return nil
	})
}

func (r *reader) readModules(ctx context.Context) error {
	return r.each(ctx, modulesSQL, func(rows *sql.Rows) error {
		var id, encrypted, numbered int
		var native, executeAs, base string
		var text sql.NullString
		var nulls, quoted, bound, onNull, compiled, deterministic, system, user sql.NullBool
		o := Object{Dependencies: []Dependency{}}
		if err := rows.Scan(&id, &o.Schema, &o.Name, &o.Parent, &native, &o.NativeKind, &encrypted, &numbered,
			&text, &nulls, &quoted, &bound, &onNull, &compiled, &executeAs, &deterministic, &system, &user, &base); err != nil {
			return err
		}
		if native == "DT" {
			o.Kind, o.NativeKind = DDLTrigger, DDLTrigger
		} else if o.Kind = sqlServerKinds[native]; o.Kind == "" || !r.selected(o.Schema) {
			return nil
		}
		o.StableID, o.QualifiedName = o.Key().ID(r.Source), catalog.QuoteSQLServer(o.Name)
		if o.Schema != "" {
			o.QualifiedName = catalog.QuoteSQLServer(o.Schema) + "." + o.QualifiedName
		}
		o.Language, o.Fingerprint = "tsql", Fingerprint{Features: []string{}}
		switch o.Kind {
		case Synonym:
			o.Language, o.Definition.State, o.Fingerprint.Complete = "none", NoText, true
			o.Dependencies = append(o.Dependencies, r.names.resolve(reference{parts: split(base), use: "alias"}, o))
		case CLR, ExtendedProcedure:
			o.Language, o.Definition.State, o.Fingerprint.Complete = "external", NoText, true
		default:
			o.Security = &Security{ExecuteAs: executeAs}
			o.Volatility = &Volatility{Deterministic: deterministic.Bool, SystemDataAccess: system.Bool, UserDataAccess: user.Bool,
				SchemaBound: bound.Bool, NullOnNullInput: onNull.Bool}
			o.Session = &Session{AnsiNulls: nulls.Bool, QuotedIdentifier: quoted.Bool}
			r.define(id, &o, text, encrypted == 1)
			for code, set := range map[string]bool{"numbered_procedure": numbered != 0, "native_compilation": compiled.Bool,
				"schema_bound": bound.Bool, "execute_as": executeAs != "caller"} {
				if set {
					o.Fingerprint.Features = append(o.Fingerprint.Features, code)
				}
			}
		}
		if o.Kind == Procedure || o.Kind == ScalarFunction || o.Kind == TableFunction || o.Kind == InlineTableFunction || o.Kind == CLR {
			o.Signature = &Signature{Parameters: []Parameter{}}
		}
		r.objects[id] = &o
		return nil
	})
}

// define never mistakes an unreadable definition for a missing object.
func (r *reader) define(id int, o *Object, text sql.NullString, encrypted bool) {
	switch {
	case encrypted:
		o.Definition.State = Encrypted
		r.gap(o.QualifiedName, "encrypted_definition")
	case !text.Valid:
		o.Definition.State = NotVisible
		r.gap(o.QualifiedName, "definition_not_visible")
	default:
		o.Definition = Definition{State: Readable, SHA256: artifact.SHA256([]byte(text.String)), Bytes: len(text.String)}
		r.text[o.StableID] = text.String
		r.outline[id] = outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: text.String, QuotedIdentifierOff: !o.Session.QuotedIdentifier})
	}
}

func (r *reader) selected(schema string) bool {
	return len(r.Source.Schemas) == 0 || slices.Contains(r.Source.Schemas, schema)
}

func (r *reader) readParameters(ctx context.Context) error {
	return r.each(ctx, parametersSQL, func(rows *sql.Rows) error {
		var id int
		var output, cursor bool
		var p Parameter
		if err := rows.Scan(&id, &p.Ordinal, &p.Name, &p.Type, &p.UserType, &p.MaxBytes, &p.Precision, &p.Scale, &p.Nullable,
			&output, &p.ReadOnly, &p.TableType, &cursor, &p.HasDefault); err != nil {
			return err
		}
		o := r.objects[id]
		if o == nil || o.Signature == nil {
			return nil
		}
		if p.TableType {
			o.Fingerprint.Features = append(o.Fingerprint.Features, "table_valued_parameter")
		} else if p.UserType != "" {
			o.Fingerprint.Features = append(o.Fingerprint.Features, "user_defined_type")
		}
		if cursor {
			o.Fingerprint.Features = append(o.Fingerprint.Features, "cursor_parameter")
		}
		if p.Ordinal == 0 {
			o.Signature.Returns = &p
			return nil
		}
		if p.Mode = "in"; output {
			p.Mode = "inout"
		}
		o.Signature.Parameters = append(o.Signature.Parameters, p)
		return nil
	})
}

func (r *reader) readColumns(ctx context.Context) error {
	return r.each(ctx, resultColumnsSQL, func(rows *sql.Rows) error {
		var id int
		var p Parameter
		if err := rows.Scan(&id, &p.Ordinal, &p.Name, &p.Type, &p.UserType, &p.MaxBytes, &p.Precision, &p.Scale, &p.Nullable); err != nil {
			return err
		}
		if o := r.objects[id]; o != nil && o.Signature != nil {
			o.Signature.Columns = append(o.Signature.Columns, p)
		}
		return nil
	})
}

func (r *reader) readTriggers(ctx context.Context) error {
	return r.each(ctx, triggersSQL, func(rows *sql.Rows) error {
		var id, parent int
		var disabled, instead, replication, first, last bool
		var event string
		if err := rows.Scan(&id, &parent, &disabled, &instead, &replication, &event, &first, &last); err != nil {
			return err
		}
		o := r.objects[id]
		if o == nil {
			return nil
		}
		if o.Trigger == nil {
			o.Trigger = &TriggerInfo{TransitionRules: catalog.TriggerTransition, Timing: "after", Level: "statement", Events: []string{}, Disabled: disabled, NotForReplication: replication}
			if instead {
				o.Trigger.Timing = "instead_of"
			}
			if k, ok := r.names.byID[parent]; ok {
				o.Trigger.TableID = k.ID(r.Source)
			}
		}
		event = strings.ToLower(event)
		o.Trigger.Events = append(o.Trigger.Events, event)
		if first {
			o.Trigger.Order = append(o.Trigger.Order, "first:"+event)
		}
		if last {
			o.Trigger.Order = append(o.Trigger.Order, "last:"+event)
		}
		return nil
	})
}

func (r *reader) readDependencies(ctx context.Context) error {
	err := r.each(ctx, dependenciesSQL, func(rows *sql.Rows) error {
		var id, target, transition int
		var class, server, database, schema, name string
		var caller, ambiguous bool
		if err := rows.Scan(&id, &class, &server, &database, &schema, &name, &target, &caller, &ambiguous, &transition); err != nil {
			return err
		}
		o := r.objects[id]
		if o == nil || o.Kind == Trigger && o.NativeKind == "sql_trigger" && transition == 1 {
			return nil
		}
		ref := reference{id: target, class: class, caller: caller || ambiguous, catalog: true}
		for _, part := range []string{server, database, schema, name} {
			if part != "" || len(ref.parts) > 0 {
				ref.parts = append(ref.parts, part)
			}
		}
		d := r.names.resolve(ref, *o)
		if o.Kind == Trigger {
			// Never repair a missing or ambiguous catalog id by guessing
			// a same-named local table from the parser's search path.
			switch {
			case database != "" || server != "":
				d.Database, d.Server, d.StableID, d.State = database, server, "", External
			case caller || ambiguous:
				d.StableID, d.State = "", Ambiguous
			case target == 0 || class != "object_or_column":
				d.StableID, d.State = "", Missing
			}
		}
		o.merge(d)
		return nil
	})
	var denied interface{ SQLErrorNumber() int32 }
	if errors.As(err, &denied) && denied.SQLErrorNumber() == 229 {
		// VIEW DEFINITION does not include SELECT on this view.
		r.gap(r.Source.Database, "expression_dependencies_not_visible")
		return nil
	}
	return err
}

// Jobs live in msdb. Most migration accounts cannot read them, which says
// nothing about the definitions in this database.
func (r *reader) readJobs(ctx context.Context) error {
	var access int
	if err := r.conn.QueryRowContext(ctx, jobAccessSQL).Scan(&access); err != nil {
		return err
	}
	if access != 1 {
		r.NotInspected = append(r.NotInspected, catalog.Gap{Scope: "msdb", Reason: "agent_jobs_not_visible"})
		return nil
	}
	jobs := map[string]*Object{}
	err := r.each(ctx, jobsSQL, func(rows *sql.Rows) error {
		var name, subsystem, command string
		var enabled bool
		var step int
		if err := rows.Scan(&name, &enabled, &step, &subsystem, &command); err != nil {
			return err
		}
		o := jobs[name]
		if o == nil {
			o = &Object{Name: name, QualifiedName: catalog.QuoteSQLServer(name), Kind: AgentJob, NativeKind: AgentJob, Language: "none",
				Definition: Definition{State: NoText}, Dependencies: []Dependency{}, Fingerprint: Fingerprint{Features: []string{}}, Job: &Job{Enabled: enabled}}
			o.StableID, jobs[name] = o.Key().ID(r.Source), o
		}
		o.Job.Steps = append(o.Job.Steps, JobStep{ID: step, Subsystem: strings.ToLower(subsystem), SHA256: artifact.SHA256([]byte(command))})
		return nil
	})
	for _, o := range jobs {
		r.Objects = append(r.Objects, *o)
	}
	return err
}

// describe adds what the text shows to what the catalog recorded.
func (r *reader) describe(o *Object, out *outline.Outline) {
	f := &o.Fingerprint
	if out != nil {
		f.OutlineStatus, f.OutlineVersion, f.Complete = out.Status, out.FormatVersion, out.Status == outline.Complete
		for _, p := range out.Problems {
			f.Problems = append(f.Problems, p.Reason)
		}
		slices.Sort(f.Problems)
		f.Problems = slices.Compact(f.Problems)
		text := r.text[o.StableID]
		tokens := sqlsyntax.Tokens(sqlsyntax.SQLServer, text, sqlsyntax.Modes{QuotedIdentifierOff: !o.Session.QuotedIdentifier})
		if o.Signature != nil {
			set := defaulted(tokens)
			for i, p := range o.Signature.Parameters {
				o.Signature.Parameters[i].HasDefault = p.HasDefault || set[p.Name]
			}
		}
		for _, ref := range parsed(out) {
			o.merge(r.names.resolve(ref, *o))
		}
		features, sets := observe(out, tokens)
		f.Features, f.ResultSets = append(f.Features, features...), sets
	}
	self := slices.IndexFunc(o.Dependencies, func(d Dependency) bool { return d.StableID == o.StableID && d.StableID != "" })
	if self >= 0 {
		f.Features = append(f.Features, "self_recursive")
	}
	for _, d := range o.Dependencies {
		switch {
		case d.Server != "":
			f.Features = append(f.Features, "linked_server")
		case d.State == External:
			f.Features = append(f.Features, "cross_database")
		case d.State == System:
			f.Features = append(f.Features, "system_object")
			if strings.HasPrefix(strings.ToLower(d.Name), "xp_") {
				f.Features = append(f.Features, "extended_procedure")
			}
		case d.Kind == "synonym":
			f.Features = append(f.Features, "synonym")
		}
	}
	if o.Trigger != nil {
		slices.Sort(o.Trigger.Events)
		slices.Sort(o.Trigger.Order)
		if o.Trigger.Timing == "instead_of" {
			f.Features = append(f.Features, "instead_of")
		}
		if o.Trigger.Disabled {
			f.Features = append(f.Features, "disabled")
		}
	}
	slices.Sort(f.Features)
	f.Features = slices.Compact(f.Features)
	slices.SortFunc(o.Dependencies, func(a, b Dependency) int { return strings.Compare(a.sortKey(), b.sortKey()) })
}

func (d Dependency) sortKey() string {
	return strings.Join([]string{d.Server, d.Database, d.Schema, d.Name, d.Kind, d.StableID, strconv.FormatBool(d.Catalog)}, "\x00")
}
