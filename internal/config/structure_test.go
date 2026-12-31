package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
)

func TestStructureApprovals(t *testing.T) {
	id := strings.Repeat("a", 64)
	flag := "{object_id: " + id + ", action: validate, approval_ref: OPS-14}"
	column := "{object_id: " + id + ", column_ordinal: 8, action: materialize, approval_ref: OPS-14}"
	load := func(text string) (config.Config, error) {
		return config.Load(write(t, filepath.Join(t.TempDir(), "migration.yaml"), minimal+"policy: {structure_approvals: ["+text+"]}\n"))
	}
	c, err := load(column + "," + flag)
	if err != nil || len(c.Policy.StructureApprovals) != 2 || c.Policy.StructureApprovals[0].Column != 0 || c.Policy.StructureApprovals[1].Column != 8 {
		t.Fatal("invalid sorted approvals", err)
	}
	for _, v := range []string{
		flag + "," + flag, column + "," + strings.Replace(column, "materialize", "virtualize", 1), strings.Replace(flag, id, "bad", 1),
		strings.Replace(flag, "validate", "disable", 1), strings.Replace(flag, "validate", "materialize", 1),
		strings.Replace(column, "materialize", "accept_nulls", 1), strings.Replace(column, "8", "-8", 1),
		strings.Replace(flag, "OPS-14", "OPS-14, approval_hash: invalid", 1), strings.Replace(column, ", approval_ref: OPS-14", "", 1),
	} {
		if _, err := load(v); err == nil {
			t.Fatal("accepted", v)
		}
	}
}
