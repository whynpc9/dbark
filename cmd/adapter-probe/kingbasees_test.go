//go:build kingbasees

package main_test

import (
	"github.com/whynpc9/dbark/internal/target/sqlprobe"
	"testing"
)

func TestKingbaseFixture(t *testing.T) {
	checkSQLTarget(t, "kingbasees", "kingbasees", sqlprobe.KingbaseDriver)
}
