package plan

import (
	"github.com/whynpc9/dbark/internal/catalog"
)

// Version 13 combines the existing source codecs with a different target
// dialect. Never infer either an older approval or a codec from the target.
const (
	PrereqVersion           = 15
	CrossVersion            = 13
	OceanBaseVersion        = 14
	SQLServerOceanBaseRules = "sqlserver_oceanbase_mysql_v1"
	PostgresOceanBaseRules  = "postgresql_oceanbase_mysql_v1"
	SQLServerKingbaseRules  = "sqlserver_kingbasees_v1"
	PostgresDM8Rules        = "postgresql_dm8_v1"
)

type endpoints struct{ source, target string }
type route struct {
	// The original contracts retain their historical versions for replay.
	current   int
	inventory int
	rules     string
}

var routes = map[endpoints]route{
	{"sqlserver", "oceanbase_mysql"}:  {OceanBaseVersion, catalog.FormatVersion, SQLServerOceanBaseRules},
	{"postgresql", "oceanbase_mysql"}: {OceanBaseVersion, catalog.PostgresStructureVersion, PostgresOceanBaseRules},
	{"sqlserver", "dm8"}:              {FormatVersion, catalog.FormatVersion, Rules},
	{"postgresql", "kingbasees"}:      {PostgresStructureVersion, catalog.PostgresStructureVersion, KingbaseStructureRules},
	{"sqlserver", "kingbasees"}:       {CrossVersion, catalog.FormatVersion, SQLServerKingbaseRules},
	{"postgresql", "dm8"}:             {CrossVersion, catalog.PostgresStructureVersion, PostgresDM8Rules},
}

func Supports(source, target string) bool {
	_, ok := routes[endpoints{source, target}]
	return ok
}

// Later versions may extend a single route without inheriting the
// target restrictions or approval rules of cross-engine plans.
func crossVersion(v int) bool { return v == CrossVersion || v == OceanBaseVersion }

func (r route) version(inventory int) int {
	if r.rules == Rules && inventory == catalog.PrereqVersion {
		return PrereqVersion
	}
	if r.rules == KingbaseStructureRules {
		switch inventory {
		case catalog.PostgresVersion:
			return PostgresVersion
		case catalog.FormatVersion:
			return ViewVersion
		}
	}
	return r.current
}

func (r route) rule(version int, transformed bool) string {
	switch r.rules {
	case Rules:
		if version == PrereqVersion {
			version = ViewVersion
		}
		switch {
		case version == 1:
			return LegacyRules
		case version == TransformVersion || version >= ScopeVersion && version <= FormatVersion && transformed:
			return TransformRules
		case version == CoreVersion || version >= ScopeVersion && version <= FormatVersion:
			return Rules
		}
	case KingbaseStructureRules:
		switch version {
		case PostgresVersion:
			return KingbaseTypesRules
		case ViewVersion:
			return KingbaseRules
		}
	}
	if version == r.current {
		return r.rules
	}
	return ""
}

func (p Plan) knownVersion() bool {
	r := routes[endpoints{p.Source.Kind, p.Target.Kind}]
	return p.Rules != "" && r.rule(p.FormatVersion, p.Rules == TransformRules) == p.Rules
}

// PostgresTypes identifies the source frame, including its guard column.
// Basic v1 PostgreSQL plans predate the typed frame.
func PostgresTypes(rules string) bool {
	return rules == KingbaseTypesRules || rules == KingbaseStructureRules || rules == PostgresDM8Rules || rules == PostgresOceanBaseRules
}

func KingbaseStructure(rules string) bool {
	return rules == KingbaseStructureRules || rules == SQLServerKingbaseRules
}

func IsOceanBase(rules string) bool {
	return rules == PostgresOceanBaseRules || rules == SQLServerOceanBaseRules
}

func (c Contract) postgresStructure() bool {
	return c.Rules == KingbaseStructureRules || c.Rules == PostgresDM8Rules || c.Rules == PostgresOceanBaseRules
}

func (c Contract) PostgresSource() bool {
	return c.Rules == KingbaseRules || PostgresTypes(c.Rules)
}
