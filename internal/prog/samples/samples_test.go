package samples

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

func setTestKey(t *testing.T, env string, fill byte) {
	t.Helper()
	t.Setenv(env, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))
}

func TestSealAndOpenRoundTripAndTamperRejection(t *testing.T) {
	const keyEnv = "DBARK_SAMPLES_TEST_KEY"
	setTestKey(t, keyEnv, 0x41)

	secretVal := "REAL_CUSTOMER_ORDER_41_VALUE"
	bundle := Bundle{
		RunID:        "0123456789abcdef",
		StableID:     strings.Repeat("a", 64),
		ObjectDigest: strings.Repeat("b", 64),
		PlanHash:     strings.Repeat("c", 64),
		Tables: []TableData{{
			StableID: strings.Repeat("d", 64),
			Name:     "Orders",
			Columns:  []string{"id", "note", "amount"},
			Rows: [][]Cell{
				{{Kind: "int", Value: "1"}, {Kind: "text", Value: secretVal}, {Kind: "decimal", Value: "99.50"}},
				{{Kind: "int", Value: "2"}, {Null: true}, {Kind: "decimal", Value: "0.00"}},
			},
		}},
	}
	cipher, ap, err := Seal(keyEnv, bundle, "edge case decimal precision", 5, time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cipher, []byte(secretVal)) {
		t.Fatal("ciphertext contains plaintext business value")
	}
	apJSON, err := json.Marshal(ap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(apJSON), secretVal) {
		t.Fatal("approval metadata leaked business value")
	}

	got, err := Open(keyEnv, ap, cipher, bundle.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tables) != 1 || len(got.Tables[0].Rows) != 2 || got.Tables[0].Rows[0][1].Value != secretVal || !got.Tables[0].Rows[1][1].Null {
		t.Fatalf("unexpected decoded bundle: %+v", got)
	}

	// Wrong key must fail.
	const otherEnv = "DBARK_SAMPLES_OTHER_KEY"
	setTestKey(t, otherEnv, 0x42)
	if _, err := Open(otherEnv, ap, cipher, bundle.RunID); err != artifact.ErrInvalid {
		t.Fatalf("expected ErrInvalid with wrong key, got %v", err)
	}

	// Tampered ciphertext must fail.
	bad := append([]byte(nil), cipher...)
	bad[len(bad)-1] ^= 0xff
	if _, err := Open(keyEnv, ap, bad, bundle.RunID); err != artifact.ErrInvalid {
		t.Fatalf("expected ErrInvalid with tampered ciphertext, got %v", err)
	}

	// Different run ID must fail AAD / key derivation.
	if _, err := Open(keyEnv, ap, cipher, "fedcba9876543210"); err != artifact.ErrInvalid {
		t.Fatalf("expected ErrInvalid with wrong run id, got %v", err)
	}

	// Tampered approval record must fail.
	tampered := ap
	tampered.Reason = "forged"
	if _, err := Open(keyEnv, tampered, cipher, bundle.RunID); err != artifact.ErrInvalid {
		t.Fatalf("expected ErrInvalid with tampered approval, got %v", err)
	}
}

func TestEncodeDateTimeOffsetPreservesSourceClock(t *testing.T) {
	// The same instant can be stored on different calendar days. Comparing
	// instants alone would miss losing the offset from the source column.
	for _, stamp := range []string{
		"2024-03-01T00:15:57.1234567+08:00",
		"2024-02-29T12:45:57.1234567-03:30",
		"2024-02-29T16:15:57.1234567Z",
	} {
		v, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatal(err)
		}
		cell, size, err := encodeCell(v, catalog.Column{Type: "datetimeoffset", Scale: 7}, 0)
		if err != nil || cell.Kind != "time" || cell.Value != stamp || size != int64(len(stamp)) {
			t.Errorf("datetimeoffset %s: got %+v (%d bytes), err %v", stamp, cell, size, err)
		}
	}
}

func TestSyntheticIsDeterministic(t *testing.T) {
	cols := []catalog.Column{
		{Name: "id", Type: "int", Nullable: false},
		{Name: "amount", Type: "decimal", Precision: 19, Scale: 4, Nullable: false},
		{Name: "note", Type: "varchar", MaxBytes: 20, Nullable: true},
		{Name: "active", Type: "bit", Nullable: false},
	}
	a := Synthetic("t1", "Orders", cols)
	b := Synthetic("t1", "Orders", cols)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("synthetic output not deterministic: %s vs %s", ja, jb)
	}
	if len(a.Rows) != 2 || a.Rows[0][0].Value != "1" || a.Rows[0][1].Value != "1.0000" || !a.Rows[1][2].Null {
		t.Fatalf("unexpected synthetic rows: %+v", a.Rows)
	}
}

func TestStreamingCrossTableBudgetStopsEarly(t *testing.T) {
	cols := []catalog.Column{{Name: "payload", Type: "varchar", MaxBytes: 1000}}
	// Budget allows table 1's header + 2 rows + table 2's header + 1 row,
	// then trips on table 2's row 2.
	total := newSizeBudget(650)
	if err := total.take(tableHeaderEstimate("t1", "T1", []string{"payload"})); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := collectRow([]any{strings.Repeat("a", 120)}, cols, 1000, 1000, total); err != nil {
			t.Fatalf("table 1 row unexpectedly rejected: %v", err)
		}
	}
	if err := total.take(tableHeaderEstimate("t2", "T2", []string{"payload"})); err != nil {
		t.Fatalf("table 2 header unexpectedly rejected: %v", err)
	}
	if _, err := collectRow([]any{strings.Repeat("b", 120)}, cols, 1000, 1000, total); err != nil {
		t.Fatalf("table 2 row 1 unexpectedly rejected: %v", err)
	}
	if _, err := collectRow([]any{strings.Repeat("c", 120)}, cols, 1000, 1000, total); err != ErrLimit {
		t.Fatalf("expected ErrLimit when crossing cumulative cross-table budget, got %v", err)
	}
}

func TestSealFinalSizeCap(t *testing.T) {
	const keyEnv = "DBARK_SAMPLES_CAP_TEST_KEY"
	setTestKey(t, keyEnv, 0x43)
	// Exceed MaxCiphertextBytes with a few large rows in Seal directly.
	chunk := strings.Repeat("x", 4<<20)
	bundle := Bundle{
		RunID:        "0123456789abcdef",
		StableID:     strings.Repeat("a", 64),
		ObjectDigest: strings.Repeat("b", 64),
		PlanHash:     strings.Repeat("c", 64),
		Tables: []TableData{{
			StableID: strings.Repeat("d", 64),
			Name:     "Big",
			Columns:  []string{"v"},
			Rows: [][]Cell{
				{{Kind: "text", Value: chunk}},
				{{Kind: "text", Value: chunk}},
				{{Kind: "text", Value: chunk}},
				{{Kind: "text", Value: chunk}},
				{{Kind: "text", Value: chunk}},
			},
		}},
	}
	if _, _, err := Seal(keyEnv, bundle, "too large", 5, time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)); err != ErrLimit {
		t.Fatalf("expected ErrLimit in Seal, got %v", err)
	}
}
