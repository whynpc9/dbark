package main

// The adapter tests run against PostgreSQL and KingbaseES in this invocation.
// Only format and buffer tests are shared with other routes.
func postgresKingbase() route {
	const (
		cli         = "cmd/dbark.Test"
		pg          = cli + "PostgresKingbase"
		kb          = cli + "Kingbase"
		spool       = "internal/spool.Test"
		pilot       = cli + "PilotPostgresKingbase"
		refused     = cli + "PilotPostgresRefusals/"
		types       = pg + "Types"
		migration   = pg + "Migration"
		structure   = pg + "Structures"
		gates       = pg + "StructureGates"
		unsupported = pg + "StructureRefusals"
		recovery    = pg + "Recovery/"
		owner       = kb + "Ownership/"
		heaps       = kb + "Spool/"
		exports     = kb + "Package"
		verify      = kb + "Verification/"
	)
	return route{
		Source: "postgresql", Target: "kingbasees", Tags: "kingbasees", Pilot: pilot,
		Env: []string{"DBARK_INTEGRATION=1", "DBARK_KINGBASEES_INTEGRATION=1"},
		Cases: []scenario{
			{"F01", "exact numeric extrema, special values, negative scales and precision gates", []string{types, pg + "UnsupportedValues", "internal/value.TestPostgresRejectsLoss"}},
			{"F02", "calendar limits, timestamp fractions, offsets and UUID", []string{types, pilot}},
			{"F03", "NULL, empty, padding, Unicode and bytea", []string{migration, types, pilot}},
			{"F04", "NULLS NOT DISTINCT needs explicit approval", []string{gates, pilot}},
			{"F05", "partial, collated, expression and composite keys", []string{unsupported, refused + "scope", structure}},
			{"F06", "permissions, RLS, cluster identity and independent checklist", []string{pg + "Refusals", refused + "scope"}},
			{"F07", "partition and inheritance edges, ONLY scans and flattening approval", []string{pg + "SpecialTypes", types}},
			{"F08", "cross-schema and folded collisions, oversized UTF-8 mapping", []string{refused + "scope", refused + "contracts"}},
			{"F09", "excluded and in-scope functions in views, defaults and checks", []string{unsupported, refused + "scope"}},
			{"F10", "generated columns, NOT VALID and disabled FK triggers", []string{pg + "StructureInventory", refused + "disabled_fk", structure, pilot}},
			{"F11", "empty tables, shared cached sequences, exhaustion, cycling and descending steps", []string{pg + "StructureCapture", gates, unsupported, structure + "/reconcile", structure + "/offline_override", pilot}},
			{"F12", "override bytes, grammar, namespace, external DDL and approval hash edits", []string{structure + "/offline_override", refused + "contracts"}},
			{"R-T01", "kill before_claim", []string{recovery + "R-T01"}},
			{"R-T02", "kill after_claim", []string{recovery + "R-T02"}},
			{"R-T03", "cancel first_row", []string{recovery + "R-T03"}},
			{"R-T04", "disconnect before_receipt", []string{recovery + "R-T04"}},
			{"R-T05", "disconnect before_commit", []string{recovery + "R-T05"}},
			{"R-T06", "forward COMMIT and discard the reply", []string{recovery + "R-T06"}},
			{"R-T07", "hold COMMIT, observe conflicting claim, then lose reply", []string{recovery + "R-T07"}},
			{"R-T08", "reject lagging readable physical standby", []string{kb + "Standby"}},
			{"R-T09", "competing controllers for one run", []string{owner + "R-T09"}},
			{"R-T10", "second run in a durably owned namespace", []string{owner + "R-T10"}},
			{"R-T11", "terminate control session with a worker in flight, defer recovery", []string{owner + "R-T11", heaps + "R-T15"}},
			{"R-T12", "missing, corrupt and forged local checkpoints", []string{recovery + "R-T12/missing", recovery + "R-T12/corrupt", recovery + "R-T12/ahead"}},
			{"R-T13", "transactional DDL interruption and sequence reconciliation", []string{recovery + "after_ddl_commit", structure + "/reconcile"}},
			{"R-T14", "same shape with a different OID, altered receipt", []string{migration, recovery + "receipt_drift"}},
			{"R-T15", "restart unsealed heap, reject direct generations and reconcile held commit", []string{heaps + "R-T15", refused + "contracts"}},
			{"R-T16", "kill after immutable blocks before whole-table receipt", []string{heaps + "R-T16"}},
			{"R-T17", "drop table receipt COMMIT reply and reconcile the same physical table", []string{heaps + "R-T17"}},
			{"R-T18", "revoke frozen-writes evidence", []string{owner + "R-T18"}},
			{"R-T19", "edit while preserving count and maximum key without independent audit", []string{owner + "R-T19"}},
			{"V01", "short capture, omitted tail, abnormal EOF and independent scan", []string{verify + "short_capture", verify + "transfer_omit_tail", verify + "transfer_abnormal_eof", verify + "independent_scan"}},
			{"V02", "opposite native text sort order", []string{verify + "opposite_order"}},
			{"V03", "extra target row outside all source ranges", []string{verify + "extra_row"}},
			{"V04", "heap multiplicity drift with more, fewer and equal rows", []string{heaps + "R-T17/multiplicity"}},
			{"V05", "same count with changed text", []string{verify + "same_count", migration}},
			{"V06", "independent canonical golden vectors and native queries", []string{"internal/value.TestPostgresGoldenFields", types, pilot}},
			{"V07", "queued values survive driver buffer reuse", []string{"internal/source.TestQueuedRowsOwnReusedBytes", types}},
			{"V08", "oversized value, tight batch and process budgets, blocked writer", []string{kb + "Backpressure", refused + "oversize"}},
			{"V09", "disk quota, short writes, interrupted publication and seal recovery", []string{exports, heaps + "R-T15", spool + "PublicationFailureLeavesNoSealedManifest"}},
			{"V10", "missing, swapped, corrupt and duplicate blocks", []string{exports + "/authentication", spool + "CompleteInventoryAndNonceDomain"}},
			{"V11", "paths, links, lengths and decompression limits", []string{exports + "/authentication", spool + "PublicationFailureLeavesNoSealedManifest", spool + "CompleteInventoryAndNonceDomain", spool + "BlockTypedRoundTrip"}},
			{"V12", "sensitive markers in output, reports, encrypted files and release isolation", []string{kb + "ReleaseExcludesFaults", exports, heaps + "R-T17", pilot}},
			{"V13", "wrong key, substitution and repeated authenticated nonces", []string{exports + "/authentication", spool + "SealRejectsRepeatedAuthenticatedNonces", spool + "SealAuditsPendingManifestInLaterWindow"}},
			{"V14", "sampled rejected at planning and before full verification", []string{refused + "contracts", pilot}},
			{"V15", "WRITES_OPEN refuses migration operations between application inserts", []string{pilot}},
		},
	}
}
