package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
)

// progWorkspaceSample grants bounded, encrypted real sample rows to one
// workspace after interactive human approval. There is deliberately no --yes
// flag so scripts and agents cannot pull real business rows into a workspace.
// As a writer on the workspace, it honors --claim and locks like lint/compile,
// releasing locks while waiting for human confirmation on the terminal.
func progWorkspaceSample(c *progCall) int {
	cfgPath := c.flags.String("config", "", "migration YAML")
	reason := c.flags.String("reason", "", "why real sample rows are needed")
	limit := c.flags.Int("limit", samples.DefaultLimit, "maximum rows per table")
	var selected []string
	c.flags.Func("table", "planned table to sample (repeatable)", func(v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("empty table")
		}
		selected = append(selected, v)
		return nil
	})
	if !c.parse(1, 1) || *cfgPath == "" || !plainText(*reason) || *limit < 1 || *limit > samples.MaxLimit {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if !ok || c.stdin == nil || !term.IsTerminal(prompt.Fd()) || !term.IsTerminal(c.stdin.Fd()) {
		fmt.Fprintln(c.stderr, "prog workspace sample requires an interactive terminal. It cannot be confirmed by a script")
		return Usage
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	if !plan.Supports(cfg.Source.Kind, cfg.Target.Kind) || !inventory.Supports(cfg.Source.Kind) {
		fmt.Fprintln(c.stderr, "unsupported source and target combination for programs")
		return Blocked
	}

	// Preflight under locks (honoring --claim), then release locks while
	// waiting for the operator to confirm on the terminal.
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if _, err := artifact.Encryption(cfg.Security.EncryptionKeyEnv, samples.Purpose, s.root.RunID); err != nil {
		s.Close()
		fmt.Fprintln(c.stderr, "expected a base64-encoded 32-byte artifact key")
		return Unsafe
	}
	if err := s.space.CheckSensitivePermissions(); err != nil {
		s.Close()
		return c.fail(err, Unsafe)
	}
	_, names, code := selectSampleTables(s, selected, c.stderr)
	if code != OK {
		s.Close()
		return code
	}
	o := s.space.Object
	beforeDigest := s.space.ObjectDigest
	beforePlan := s.root.PlanHash
	beforeRun := s.root.RunID
	s.Close()
	c.locks.Release(locks.Root)

	fmt.Fprintf(prompt, "Approve bounded real sample rows for %s (%s)?\n", o.QualifiedName, o.StableID[:16])
	fmt.Fprintf(prompt, "Tables: %s\n", strings.Join(names, ", "))
	fmt.Fprintf(prompt, "Limit: at most %d row(s) per table\n", *limit)
	fmt.Fprintf(prompt, "Reason: %s\n", *reason)
	fmt.Fprintf(prompt, "The workspace will be marked sensitive. Sample rows are encrypted in %s using %s and protected with owner-only permissions.\n",
		samples.File, cfg.Security.EncryptionKeyEnv)
	fmt.Fprint(prompt, "Type the full name to confirm real sample rows: ")
	line, err := bufio.NewReader(c.stdin).ReadString('\n')
	if err != nil || strings.TrimRight(line, "\r\n") != o.QualifiedName {
		fmt.Fprintln(prompt, "not confirmed, nothing changed")
		return Usage
	}

	// Re-acquire locks and verify claim, digest, plan, run and permissions.
	s, err = c.open(o.StableID)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	if s.root.RunID != beforeRun || s.root.PlanHash != beforePlan || s.space.ObjectDigest != beforeDigest {
		fmt.Fprintln(c.stderr, "the object or bound plan changed while you were asked. Nothing was sampled")
		return Unsafe
	}
	if err := s.space.CheckSensitivePermissions(); err != nil {
		return c.fail(err, Unsafe)
	}
	entries, _, code := selectSampleTables(s, selected, c.stderr)
	if code != OK {
		return code
	}

	dsn, err := cfg.Source.Resolve()
	if err != nil {
		fmt.Fprintln(c.stderr, "cannot resolve source credential")
		return Usage
	}
	db, err := source.Open(cfg.Source.Kind, dsn, cfg.Source.CAFile)
	if err != nil {
		fmt.Fprintln(c.stderr, "invalid source URL or trust root")
		return Usage
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	fmt.Fprintln(c.stderr, "reading bounded real sample rows from the source")
	data, err := samples.FetchSQLServer(ctx, db, s.root.Inventory.Source, entries, *limit, cfg.Limits.MaxValueBytes, cfg.Limits.MaxRowBytes)
	if err != nil {
		if source.IsCertificateError(cfg.Source.Kind, err) {
			fmt.Fprintln(c.stderr, "source TLS verification failed")
			return Unsafe
		}
		return c.fail(err, Blocked)
	}
	bundle := samples.Bundle{
		RunID:        s.root.RunID,
		StableID:     o.StableID,
		ObjectDigest: s.space.ObjectDigest,
		PlanHash:     s.root.PlanHash,
		Tables:       data,
	}
	ciphertext, ap, err := samples.Seal(cfg.Security.EncryptionKeyEnv, bundle, *reason, *limit, time.Now())
	if err != nil {
		return c.fail(err, Unsafe)
	}
	sourceText, err := s.space.Read(workspace.SourceFile)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	draft, _, err := s.builder.draft(o, string(sourceText), &ap)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.space.ApproveRealSamples(ciphertext, ap, draft); err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.gather(); err != nil {
		return c.fail(err, Unsafe)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "approved encrypted real sample rows for %s (sensitive workspace, approval %s)\n", o.QualifiedName, ap.ApprovalHash[:16])
	for _, t := range ap.Tables {
		fmt.Fprintf(&text, "  %s: %d row(s)\n", t.Name, t.RowCount)
	}
	return c.emit(struct {
		stateResult
		Sensitive   bool             `json:"sensitive"`
		FixtureMode string           `json:"fixture_mode"`
		Approval    samples.Approval `json:"approval"`
	}{
		stateResult: s.state("real_samples_approved"),
		Sensitive:   s.space.Privacy.Sensitive,
		FixtureMode: s.space.Privacy.FixtureMode,
		Approval:    ap,
	}, text.String(), OK)
}

func selectSampleTables(s *subject, selected []string, stderr io.Writer) ([]plan.Entry, []string, int) {
	if len(s.context.Relations) == 0 {
		fmt.Fprintln(stderr, samples.ErrNoRelations)
		return nil, nil, Blocked
	}
	matchRel := func(r progctx.Relation, want string) bool {
		plain := strings.ReplaceAll(strings.ReplaceAll(r.Source, "[", ""), "]", "")
		return want == r.StableID || want == r.Source || want == plain || want == r.Name
	}
	var chosen []progctx.Relation
	if len(selected) == 0 {
		chosen = slices.DeleteFunc(slices.Clone(s.context.Relations), func(r progctx.Relation) bool { return r.Kind == "view" })
	} else {
		seen := map[string]bool{}
		for _, want := range selected {
			var found []progctx.Relation
			for _, r := range s.context.Relations {
				if matchRel(r, want) {
					found = append(found, r)
				}
			}
			if len(found) != 1 {
				fmt.Fprintln(stderr, "requested table is not uniquely listed in this object's context")
				return nil, nil, Usage
			}
			if !seen[found[0].StableID] {
				seen[found[0].StableID] = true
				chosen = append(chosen, found[0])
			}
		}
	}
	entries := make([]plan.Entry, 0, len(chosen))
	names := make([]string, 0, len(chosen))
	for _, r := range chosen {
		idx := slices.IndexFunc(s.builder.plan.Objects, func(e plan.Entry) bool { return e.StableID == r.StableID })
		if idx < 0 || r.Kind == "view" || s.builder.plan.Objects[idx].Decision != plan.Auto {
			fmt.Fprintln(stderr, "requested table is not approved in the migration plan")
			return nil, nil, Blocked
		}
		entries = append(entries, s.builder.plan.Objects[idx])
		names = append(names, r.Source)
	}
	return entries, names, OK
}
