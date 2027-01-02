//go:build kingbasees

package sqlprobe

import (
	"errors"
	"os"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/kbdriver"
)

func TestVendorArchiveAndSessionOptions(t *testing.T) {
	sum, err := profile.FileSHA256(os.Getenv("GOKB_ZIP"))
	if err != nil || sum != KingbaseDriver.SHA256 {
		t.Fatal("Gokb archive does not match lock")
	}
	if _, err := profile.New("kingbasees", "target", KingbaseDriver); err != nil {
		t.Fatal(err)
	}
	if kbdriver.Quote("p' \\ sslmode=disable") != "'p\\' \\\\ sslmode=disable'" {
		t.Fatal("Gokb keyword injection")
	}
	for _, key := range []string{"KINGBASE_SERVICE", "KINGBASE_OPTIONS", "KINGBASE_SSLMODE", "KCITZ"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "unsafe")
			_, _, err := Kingbase(t.Context(), target.Options{DSN: "kingbase://dbark_probe:secret@127.0.0.1:54321/dbark_probe", ValueBytes: 1})
			if !errors.Is(err, target.ErrDSN) {
				t.Fatal("ambient driver settings accepted")
			}
		})
	}
}
