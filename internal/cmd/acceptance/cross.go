package main

func sqlServerKingbase() route {
	return crossRoute("sqlserver", "kingbasees", "SQLServerKingbase")
}

func sqlServerOceanBase() route {
	return crossRoute("sqlserver", "oceanbase_mysql", "SQLServerOceanBase")
}

func postgresOceanBase() route {
	return crossRoute("postgresql", "oceanbase_mysql", "PostgresOceanBase")
}

func postgresDM8() route {
	return crossRoute("postgresql", "dm8", "PostgresDM8")
}

// Only format, admission and release checks can run without both endpoints.
// The CLI scenarios below are rooted in the selected pair's own fixtures.
func crossRoute(source, target, pair string) route {
	const (
		cli   = "cmd/dbark.Test"
		spool = "internal/spool.Test"
	)
	approval := "internal/plan.TestCrossRouteApprovals"
	pilot := cli + "Pilot" + pair
	base := cli + pair
	tags := target
	if target == "oceanbase_mysql" {
		// Share one isolated tenant per pairing. Each subtest has a
		// distinct application database, owner and run.
		tags = "oceanbase"
		base += "/"
		pilot = base + "Pilot"
	}
	basic, gates := base+"Basic", base+"Gates/"
	objects, contracts := gates+"objects", gates+"contracts"
	rec, heaps := base+"Recovery/", base+"Spool/"
	exports, verify := base+"Package", base+"Verification/"
	env := "DBARK_KINGBASEES_INTEGRATION=1"
	release, golden := cli+"KingbaseReleaseExcludesFaults", "internal/value.TestCoreGolden"
	var hierarchy []string
	short, independent, content := verify+"short_capture", verify+"independent_scan", verify
	standby, concurrent, owner := rec+"R-T08", rec+"R-T09", rec+"R-T10"
	terminate := []string{rec + "R-T11", heaps + "R-T15"}
	ddl := []string{rec + "after_ddl_commit"}
	identity := []string{basic + "/R-T14", rec + "receipt_drift"}
	standbyPoint := "refuse a lagging physical standby"
	generatorPoint := "empty tables, shared, descending, non-unit and cyclic sequences, next application values"
	if target == "oceanbase_mysql" {
		env = "DBARK_OCEANBASE_INTEGRATION=1"
		approval = "internal/plan.TestOceanBaseApprovals"
		release = cli + "OceanBaseReleaseExcludesFaults"
		if source == "postgresql" {
			golden = "internal/value.TestPostgresGoldenFields"
			hierarchy = []string{base + "Hierarchy"}
		}
		standbyPoint = "refuse a real WEAK receipt session before reconciliation"
		generatorPoint = "empty tables, block unproved identity and shared, descending, non-unit and cyclic sequence continuation"
		ddl = nil
		for _, name := range []string{"bootstrap", "intent", "unowned", "altered", "populated", "view", "foreign"} {
			ddl = append(ddl, rec+"R-T13/"+name)
		}
		identity = append(identity, rec+"truncated_table")
	}
	if target == "dm8" {
		approval = "internal/plan.TestCrossPostgresDM8Contract"
		env = "DBARK_DM8_INTEGRATION=1"
		release, golden = cli+"DM8ReleaseExcludesFaults", "internal/value.TestPostgresGoldenFields"
		hierarchy = []string{base + "Hierarchy"}
		short, independent, content = verify+"short_initial_cursor", verify+"independent_coverage_rejects_missing_range", basic+"/"
		standby, concurrent, owner = rec+"R-T08_standby", rec+"R-T09_concurrent_controllers", rec+"R-T10_durable_owner"
		terminate = []string{rec + "R-T11_cancel_active_writer", rec + "R-T11_unclaimed_transaction"}
		ddl = []string{rec + "R-T13_initial_DDL", rec + "R-T13_intent", rec + "R-T13_replaced", rec + "R-T13_altered", rec + "R-T13_unowned"}
		identity = []string{rec + "R-T14_recreated_table", rec + "identity_and_ledger"}
	}
	return route{
		Source: source, Target: target, Tags: tags, Pilot: pilot,
		Env: []string{"DBARK_INTEGRATION=1", env},
		Cases: []scenario{
			{"F01", "exact numeric extrema, precision guards and declared scale", append([]string{basic, objects, approval}, hierarchy...)},
			{"F02", "temporal range and precision, UUID and source-specific history or offset semantics", []string{basic, gates + "values", objects}},
			{"F03", "NULL, empty values, padding, Unicode and binary", []string{basic, pilot}},
			{"F04", "nullable unique key with an explicit behavior decision", []string{pilot}},
			{"F05", "filtered composite unique key and collation gates", []string{objects}},
			{"F06", "permissions and an independent expected object checklist", []string{gates + "gaps", pilot}},
			{"F07", "PostgreSQL partitions and multiple inheritance scanned once per physical relation", hierarchy},
			{"F08", "name collisions across schemas and target identifier rules", []string{objects, "internal/plan.TestNameRulesAndCollisionBoundaries"}},
			{"F09", "out-of-scope function dependencies in a default, check and view", []string{objects}},
			{"F10", "generated values and untrusted constraint validation", []string{objects, pilot}},
			{"F11", generatorPoint, []string{basic, objects, pilot}},
			{"F12", "overrides, grammar, namespace, rule set, plan and DDL edits", []string{contracts, approval}},
			{"R-T01", "kill before_claim", []string{rec + "R-T01"}},
			{"R-T02", "kill after_claim", []string{rec + "R-T02"}},
			{"R-T03", "cancel first_row", []string{rec + "R-T03"}},
			{"R-T04", "disconnect before_receipt", []string{rec + "R-T04"}},
			{"R-T05", "disconnect before_commit", []string{rec + "R-T05"}},
			{"R-T06", "forward COMMIT and discard the reply", []string{rec + "R-T06"}},
			{"R-T07", "hold COMMIT, observe competing claim and lose reply", []string{rec + "R-T07"}},
			{"R-T08", standbyPoint, []string{standby}},
			{"R-T09", "competing controllers for one run", []string{concurrent}},
			{"R-T10", "second run in an owned namespace", []string{owner}},
			{"R-T11", "lost control session with work in flight", terminate},
			{"R-T12", "missing, corrupt and forged checkpoints", []string{rec + "R-T12/missing", rec + "R-T12/corrupt", rec + "R-T12/ahead"}},
			{"R-T13", "reconcile interrupted DDL", ddl},
			{"R-T14", "same-shape replacement and altered receipts", identity},
			{"R-T15", "interrupt the unsealed table spool and restart", []string{heaps + "R-T15"}},
			{"R-T16", "kill before the whole-table receipt", []string{heaps + "R-T16"}},
			{"R-T17", "lose the table receipt commit reply and reconcile", []string{heaps + "R-T17"}},
			{"R-T18", "revoke frozen-writes evidence", []string{rec + "R-T18"}},
			{"R-T19", "change content while preserving count and maximum key", []string{rec + "R-T19"}},
			{"V01", "short capture, omitted tail, abnormal EOF and independent scan", []string{short, verify + "transfer_omit_tail", verify + "transfer_abnormal_eof", independent}},
			{"V02", "opposite native sort orders", []string{content + "opposite_order"}},
			{"V03", "extra row outside the source range", []string{content + "extra_row"}},
			{"V04", "heap multiplicity drift", []string{heaps + "R-T17/multiplicity"}},
			{"V05", "same count with changed text", []string{content + "same_count"}},
			{"V06", "canonical golden vectors and independent native queries", []string{golden, basic, pilot}},
			{"V07", "queued values survive driver buffer reuse", []string{"internal/source.TestQueuedRowsOwnReusedBytes", basic}},
			{"V08", "batch and process budgets with a blocked writer", []string{base + "Backpressure", gates + "values"}},
			{"V09", "short writes, disk quota and interrupted publication", []string{exports, heaps + "R-T15", spool + "PublicationFailureLeavesNoSealedManifest"}},
			{"V10", "missing, swapped, corrupt and duplicate blocks", []string{exports + "/authentication", spool + "CompleteInventoryAndNonceDomain"}},
			{"V11", "paths, links, lengths and decompression bounds", []string{exports + "/authentication", spool + "PublicationFailureLeavesNoSealedManifest", spool + "CompleteInventoryAndNonceDomain", spool + "BlockTypedRoundTrip"}},
			{"V12", "redaction in public artifacts and fault hook isolation", []string{release, exports, heaps + "R-T17", pilot}},
			{"V13", "wrong key, substitution and authenticated nonce reuse", []string{exports + "/authentication", spool + "SealRejectsRepeatedAuthenticatedNonces", spool + "SealAuditsPendingManifestInLaterWindow"}},
			{"V14", "sampled verification refused at both gates", []string{contracts, pilot}},
			{"V15", "WRITES_OPEN refuses migration operations between application inserts", []string{pilot}},
		},
	}
}
