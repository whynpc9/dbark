//go:build !dbarkfaults

package capture

import "github.com/whynpc9/dbark/internal/source"

func scanCheckpoint(rows source.Rows, _ scanPurpose, _ Chunk) source.Rows { return rows }

func discoveryCheckpoint() {}

func exportCheckpoint(bool) {}

func sealCheckpoint() {}
