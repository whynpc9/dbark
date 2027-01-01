//go:build oceanbase

package sqlprobe

import (
	"context"
	"strings"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target/obdriver"
)

// Measure the DDL limits in the actual tenant. The ASCII probe gives a
// conservative byte budget even for multibyte identifiers.
func (oceanbase) limits(ctx context.Context, f *fixture, r *profile.Report) error {
	name := f.data + strings.Repeat("x", profile.OceanBaseIdentifiers-len(f.data))
	if err := f.create(ctx, name, "id int primary key,k varbinary(16384), n decimal(65,30), b tinyint(1), "+
		"g int generated always as (`id` + 1) stored, unique key ix (k), constraint ck check (b in (0,1))"); err != nil {
		return err
	}
	for _, test := range []struct {
		name, fields string
		code         uint16
	}{
		{name + "x", "id int", 1059},
		{f.data + "_k", "k varbinary(16385) primary key", 1071},
		{f.data + "_p", "n decimal(66,30)", 1426},
		{f.data + "_s", "n decimal(65,31)", 1425},
	} {
		if err := f.create(ctx, test.name, test.fields); !obdriver.IsError(err, test.code) {
			return errValue
		}
	}
	c := f.control
	key := strings.Repeat("a", profile.OceanBaseIndexBytes)
	decimal := "-" + strings.Repeat("9", 35) + "." + strings.Repeat("8", 30)
	stmt := "INSERT INTO " + name + " (id,k,n,b) VALUES (?,?,?,?)"
	if _, err := c.ExecContext(ctx, stmt, 1, []byte(key), decimal, true); err != nil {
		return err
	}
	if err := obdriver.Warnings(ctx, c); err != nil {
		return err
	}
	var k, n string
	var b, g int
	if err := c.QueryRowContext(ctx, "SELECT k,n,b,g FROM "+name).Scan(&k, &n, &b, &g); err != nil || k != key || n != decimal || b != 1 || g != 2 {
		return errValue
	}
	if _, err := c.ExecContext(ctx, stmt, 2, nil, nil, 2); !obdriver.IsError(err, 3819) {
		return errValue
	}
	r.Record("max_identifier_bytes", profile.Supported, "ASCII table name, conservative UTF-8 byte cap", "64 accepted and 65 refused with 1059")
	r.VerifiedBytes("max_identifier_bytes", profile.OceanBaseIdentifiers)
	r.Record("max_index_bytes", profile.Supported, "unprefixed binary key", "16384 bytes written and read, 16385 refused with 1071")
	r.VerifiedBytes("max_index_bytes", profile.OceanBaseIndexBytes)
	for key, value := range map[string]int64{"max_decimal_precision": profile.OceanBasePrecision, "max_decimal_scale": profile.OceanBaseScale} {
		r.Record(key, profile.Supported, "DECIMAL(65,30) exact text", "65 digits round-tripped, precision 66 and scale 31 refused with 1426 and 1425")
		cap := r.Profile.Capabilities[key]
		cap.VerifiedCount = value
		r.Profile.Capabilities[key] = cap
	}
	return nil
}
