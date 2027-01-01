package load

import (
	"context"

	"github.com/whynpc9/dbark/internal/artifact"
)

type Progress struct {
	Status          string   `json:"status"`
	CompletedChunks int      `json:"completed_chunks"`
	LoadedRows      int64    `json:"loaded_rows"`
	UnknownChunks   []string `json:"unknown_chunks,omitempty"`
}

type Status struct {
	Status          string       `json:"status"`
	ReadyForCutover bool         `json:"ready_for_cutover"`
	RunID           string       `json:"run_id"`
	Target          Progress     `json:"target"`
	CacheState      string       `json:"cache_state"`
	Cache           *Progress    `json:"cache,omitempty"`
	Differences     []string     `json:"differences"`
	Tables          []Generation `json:"current_generations,omitempty"`
	Retired         []Generation `json:"retired_generations,omitempty"`
}

func validStatus(s string) bool {
	switch s {
	case "PREPARING", "LOADING", "DATA_LOADED", "VERIFYING", "BLOCKED", "SAMPLED", "READY_FOR_CUTOVER", "PAUSED", "RECOVERY_REQUIRED", "WRITES_OPEN":
		return true
	}
	return false
}

// Observe never takes the controller lock, modifies the cache or gives a
// missing receipt the meaning "rolled back". Counts are committed facts.
func Observe(ctx context.Context, dir string, b Binding, dst Observer) (Status, error) {
	p, err := dst.Progress(ctx, dir, b)
	if err != nil {
		return Status{}, err
	}
	if !validStatus(p.Status) || p.CompletedChunks < 0 || p.LoadedRows < 0 {
		return Status{}, artifact.ErrInvalid
	}
	c, state, err := b.cache(dir)
	if err != nil {
		return Status{}, err
	}
	s := Status{Status: p.Status, RunID: b.RunID, Tables: b.Tables, Retired: b.Retired, Target: p, CacheState: state, Differences: []string{}}
	if state != "present" {
		s.Differences = append(s.Differences, "cache_"+state)
		return s, nil
	}
	s.Cache = &Progress{c.Status, c.CompletedChunks, c.LoadedRows, c.UnknownChunks}
	if p.Status != c.Status {
		s.Differences = append(s.Differences, "status")
	}
	if p.CompletedChunks != c.CompletedChunks {
		s.Differences = append(s.Differences, "completed_chunks")
	}
	if p.LoadedRows != c.LoadedRows {
		s.Differences = append(s.Differences, "loaded_rows")
	}
	if len(c.UnknownChunks) != 0 {
		s.Differences = append(s.Differences, "unknown_chunks")
	}
	s.ReadyForCutover = p.Status == "READY_FOR_CUTOVER" && len(s.Differences) == 0
	return s, nil
}
