//go:build dm8 && !dbarkfaults

package dm8

import (
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
)

func (m *migration) Store(w load.Work) target.Store[capture.Row] {
	return &chunkStore{migration: m, work: w}
}

func sequenceCheckpoint(after bool)                {}
func activationCheckpoint()                        {}
func ddlCheckpoint(d creation, rename, after bool) {}
func generationCheckpoint(point string)            {}
