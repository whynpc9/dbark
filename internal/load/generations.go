package load

import (
	"math"
	"path/filepath"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
)

const generationFile = "generations.json"

// recovery.json always pins generation one. The optional journal records
// consecutive physical replacements and must reconstruct that same root.
func (b Binding) validGenerations() bool {
	if len(b.Retired) > 0 && (b.Preparing || b.FormatVersion < RecoveryVersion) {
		return false
	}
	numbers := make(map[string]int)
	ids := make(map[int64]bool)
	for _, g := range b.Retired {
		if !digest(g.TableID) || g.PhysicalID <= 0 || ids[g.PhysicalID] || g.Number != numbers[g.TableID]+1 {
			return false
		}
		ids[g.PhysicalID], numbers[g.TableID] = true, g.Number
	}
	seen := make(map[string]bool)
	for _, g := range b.Tables {
		if !digest(g.TableID) || g.PhysicalID <= 0 || ids[g.PhysicalID] || seen[g.TableID] ||
			g.Number != numbers[g.TableID]+1 || g.Number > math.MaxInt32 {
			return false
		}
		ids[g.PhysicalID], seen[g.TableID] = true, true
		delete(numbers, g.TableID)
	}
	return len(numbers) == 0
}

func (b Binding) originalHash() string {
	first := make(map[string]Generation)
	for _, g := range b.Retired {
		if g.Number == 1 {
			first[g.TableID] = g
		}
	}
	b.Tables = slices.Clone(b.Tables)
	for i, g := range b.Tables {
		if g.Number != 1 {
			b.Tables[i] = first[g.TableID]
		}
	}
	b.Retired = nil
	sum, _ := b.hash()
	return sum
}

// An older cache is harmless only when each superseded physical identity
// was independently anchored. Never let a cache supply a new generation.
func (b Binding) knownTables(tables []Generation) bool {
	if len(tables) != len(b.Tables) {
		return false
	}
	for i, g := range tables {
		if g.TableID != b.Tables[i].TableID || g != b.Tables[i] && !slices.Contains(b.Retired, g) {
			return false
		}
	}
	return true
}

// ReplaceGeneration is called under the controller lock after checking the
// new empty table, before the target transaction can activate it for writes.
func (b Binding) ReplaceGeneration(dir string, old, next Generation) (Binding, error) {
	current, err := ReadBinding(dir)
	i := slices.Index(b.Tables, old)
	if err != nil || current.Hash != b.Hash || i < 0 || next.TableID != old.TableID || next.Number != old.Number+1 {
		return Binding{}, artifact.ErrInvalid
	}
	b.Tables = slices.Clone(b.Tables)
	b.Tables[i] = next
	b.Retired = append(slices.Clone(b.Retired), old)
	b.Hash, err = b.hash()
	if err != nil || !b.valid() || artifact.ReplaceJSON(filepath.Join(dir, generationFile), b) != nil {
		return Binding{}, artifact.ErrInvalid
	}
	return b, nil
}
