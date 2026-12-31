package capture

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestApprovedProjectionPreservesFreezeEvidence(t *testing.T) {
	r := Reader{}
	r.Plan.Rules, r.Plan.Target.InlineBytes = plan.TransformRules, 7900
	r.Limits.MaxValueBytes = 8000
	r.Profile.Profile.Capabilities = map[string]profile.Capability{
		"max_verified_value_bytes": {VerifiedBytes: 8000}, "max_verified_row_bytes": {VerifiedBytes: 16000},
	}
	o := plan.Entry{Object: catalog.Object{StableID: "table", Structure: catalog.Structure{Columns: []catalog.Column{
		{Ordinal: 1, Type: "int"}, {Ordinal: 3, Type: "time", Scale: 7, Nullable: true},
		{Ordinal: 4, Type: "nvarchar", MaxBytes: 8}, {Ordinal: 6, Type: "datetimeoffset", Scale: 7, Nullable: true},
	}}}}
	for _, c := range o.Columns {
		m := plan.Mapping{Column: c.Ordinal, LossPolicy: "exact_only"}
		m.Canonical.Nullable = c.Nullable
		if c.Ordinal == 3 || c.Ordinal == 6 {
			m.LossPolicy = "approved_transform"
			m.Transform = &plan.Transformation{Rule: plan.TruncateMicros, Approved: true, ApprovalHash: strings.Repeat("a", 64)}
			if c.Ordinal == 6 {
				m.Transform.Rule = plan.OffsetToUTC
				m.Transform.ApprovalHash = strings.Repeat("b", 64)
			}
		}
		o.Mappings = append(o.Mappings, m)
	}
	observed := domains(o)
	clock := time.Date(1, 1, 1, 23, 59, 59, 999999900, time.UTC)
	z := time.Date(2024, 2, 29, 23, 58, 57, 123456700, time.FixedZone("", -14*3600))
	input := func(tm, offset any) Row { return Row{int64(1), tm, []byte{'a', 0}, offset} }
	pair, err := r.decode(o, input(clock, z), observed)
	if err != nil || pair.original[1] != clock || pair.original[3] != z ||
		pair.projected[1].(time.Time).Format("15:04:05.0000000") != "23:59:59.9999990" ||
		pair.projected[3].(time.Time).Format("2006-01-02T15:04:05.0000000 -07:00") != "2024-03-01T13:58:57.1234567 +00:00" ||
		pair.original[2] != "a" || pair.projected[2] != "a" {
		t.Fatal("wrong original or projected row", err)
	}
	for _, row := range []Row{input(nil, nil), input(clock.Add(-900*time.Nanosecond), z.UTC())} {
		if _, err := r.decode(o, row, observed); err != nil {
			t.Fatal(err)
		}
	}
	tab := Table{Rows: 3, Preflight: observed}
	if !tab.checked(o) || observed[1].Affected != 1 || observed[3].Affected != 1 || observed[1].NonNull != 2 || observed[2].Affected != 0 {
		t.Fatal("NULL or unchanged values counted as loss")
	}
	observed[1].Affected = 3
	if tab.checked(o) {
		t.Fatal("more losses than non-null values")
	}
	observed[1].Affected = 1
	observed[3].ApprovalHash = observed[1].ApprovalHash
	if tab.checked(o) {
		t.Fatal("mismatched approval accepted")
	}
	// Truncation must never repair invalid source precision. Changing the
	// offset can also move an otherwise valid date into DM8's calendar gap.
	for _, row := range []Row{input(clock.Add(time.Nanosecond), z), input("12:03:00", z),
		input(nil, time.Date(1582, 10, 15, 0, 0, 0, 0, time.FixedZone("", 3600)))} {
		if _, err := r.decode(o, row, nil); !errors.Is(err, ErrValue) {
			t.Fatal("unapproved conversion")
		}
	}
	o.Mappings[1].Transform.Approved = false
	if _, err := r.decode(o, input(clock, z), nil); !errors.Is(err, ErrValue) {
		t.Fatal("draft transformation allowed")
	}
}
