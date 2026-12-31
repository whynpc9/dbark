package source

import (
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

func TestArchiveLocks(t *testing.T) {
	for kind, d := range drivers {
		t.Run(kind, func(t *testing.T) {
			testkit.CheckArchive(t, d)
		})
	}
}
