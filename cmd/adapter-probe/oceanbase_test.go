//go:build oceanbase

package main_test

import (
	"github.com/whynpc9/dbark/internal/target/sqlprobe"
	"testing"
)

func TestOceanBaseFixture(t *testing.T) {
	checkSQLTarget(t, "oceanbase_mysql", "oceanbase", sqlprobe.OceanBaseDriver)
}
