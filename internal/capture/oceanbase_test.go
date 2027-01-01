package capture

import (
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestOceanBasePreflight(t *testing.T) {
	pg := &catalog.PostgresType{Family: "builtin", Modifier: -1}
	for _, test := range []struct {
		col   catalog.Column
		input any
		ok    bool
	}{
		{catalog.Column{Type: "datetimeoffset", Scale: 7}, time.Date(1, 1, 2, 3, 4, 5, 123456700, time.FixedZone("", -14*3600)), true},
		{catalog.Column{Type: "datetime2", Scale: 7}, time.Date(2020, 1, 2, 3, 4, 5, 123456700, time.UTC), false},
		{catalog.Column{Type: "date"}, time.Date(999, 12, 31, 0, 0, 0, 0, time.UTC), false},
		{catalog.Column{Type: "date"}, time.Date(1582, 10, 10, 0, 0, 0, 0, time.UTC), true},
		{catalog.Column{Type: "time", Scale: 6, Postgres: pg}, "24:00:00", false},
		{catalog.Column{Type: "timestamptz", Scale: 6, Postgres: pg}, "0999-12-31 23:59:59+00", false},
		{catalog.Column{Type: "timestamptz", Scale: 6, Postgres: pg}, "1000-01-01 00:00:00.123456+00", true},
		{catalog.Column{Type: "numeric", Precision: 65, Scale: 30, Postgres: pg}, "NaN", false},
	} {
		rule := plan.SQLServerOceanBaseRules
		if test.col.Postgres != nil {
			rule = plan.PostgresOceanBaseRules
		}
		for _, sealed := range []bool{true, false} {
			if _, _, _, err := decodeField(test.col, test.input, sealed, rule); (err == nil) != test.ok {
				t.Errorf("%s sealed=%t got %v", test.col.Type, sealed, err)
			}
		}
	}
}
