//go:build dm8

package dm8

import (
	"context"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

var _ sandbox.ViewInspector = (*programBox)(nil)

// ViewFingerprint binds the planner's DDL and the server's stored text
// separately, as in inspectView. DM8 can drop quotes and rewrite aliases.
func (b *programBox) ViewFingerprint(ctx context.Context, p sandbox.Physical, spec sandbox.ViewSpec) (string, error) {
	if p.Kind != sandbox.View || !p.Valid || p.ID <= 0 || p.Name != spec.Name || len(spec.Columns) == 0 || len(spec.Tables) == 0 {
		return "", sandbox.ErrDependency
	}
	var names []string
	for _, c := range spec.Columns {
		names = append(names, ident(c.Name))
	}
	prefix := "CREATE VIEW " + ident(b.user) + "." + ident(p.Name) + " (" + strings.Join(names, ", ") + ") AS "
	query, ok := strings.CutPrefix(spec.DDL, prefix)
	if !ok || query == "" {
		return "", sandbox.ErrDependency
	}
	id, text, cols, err := readView(ctx, b.conn, p.Name)
	if err != nil {
		return "", err
	}
	if id != p.ID || !slices.EqualFunc(cols, spec.Columns, viewColumnMatches) {
		return "", sandbox.ErrDependency
	}
	want := map[objectKey]bool{}
	for _, name := range spec.Tables {
		want[objectKey{"TABLE", name}] = true
	}
	match, err := viewDependencies(ctx, b.conn, b.user, p.Name, want, len(spec.Tables))
	if err != nil {
		return "", err
	}
	if !match {
		return "", sandbox.ErrDependency
	}
	return artifact.Hash(struct {
		Approved, Observed string
		Columns            []columnShape
		Tables             []string
	}{artifact.SHA256([]byte(spec.DDL)), artifact.SHA256([]byte(text)), cols, spec.Tables})
}
