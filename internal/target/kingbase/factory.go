//go:build kingbasees && !dbarkfaults

package kingbase

import (
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
)

func (m *migration) Store(w load.Work) target.Store[capture.Row] {
	return &chunkStore{migration: m, work: w}
}

func preparationCheckpoint() {}

func sequenceCheckpoint() {}

func (e endpoint) controller() endpoint { return e }

func beforeTableReceipt() {}
func beforeTableCommit()  {}
