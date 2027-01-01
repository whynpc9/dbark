package main

func sqlServerDM8() route {
	const (
		cli       = "cmd/dbark.Test"
		plan      = "internal/plan.Test"
		catalog   = "internal/catalog.Test"
		spool     = "internal/spool.Test"
		pilot     = cli + "PilotSQLServerDM8"
		refused   = cli + "PilotSQLServerRefusals"
		types     = cli + "TypesSQLServerDM8"
		structure = cli + "StructureSQLServerDM8"
		resume    = cli + "ResumeSQLServerDM8/"
		owner     = cli + "OwnershipSQLServerDM8/"
		heaps     = cli + "KeylessSQLServerDM8"
		exports   = cli + "PackageSQLServerDM8"
		verify    = cli + "VerifySQLServerDM8"
	)
	return route{
		Source: "sqlserver", Target: "dm8", Tags: "dm8", Pilot: pilot,
		Env: []string{"DBARK_INTEGRATION=1", "DBARK_DM8_INTEGRATION=1"},
		Cases: []scenario{
			{"F01", "decimal extrema, negative scale and precision refusal", []string{types, verify, plan + "OutOfScopeDeclarations", plan + "MeasuredPrecisionAndRowBudget"}},
			{"F02", "calendar, fractional seconds, offset, UUID, rowversion", []string{types}},
			{"F03", "NULL, empty, padding, Unicode and binary", []string{types, pilot}},
			{"F04", "nullable unique key needs approval", []string{structure, plan + "StructureNullRuleApproval"}},
			{"F05", "filtered, composite and collated keys", []string{refused, structure, catalog + "SQLServerStructure", plan + "StructureSpecialIndexes"}},
			{"F06", "visibility, RLS, independent checklist", []string{catalog + "SQLServerVisibilityAndDependencies", cli + "InspectPlanSQLServer", cli + "ScopeSQLServerDM8"}},
			{"F07", "PostgreSQL partitions and inheritance only", nil},
			{"F08", "schema collision, folding and shortening", []string{refused, plan + "NameRulesAndCollisionBoundaries", cli + "ScopeSQLServerDM8"}},
			{"F09", "function dependencies in view, default and check", []string{refused, catalog + "SQLServerStructure", plan + "StructureExcludedFunction", plan + "ViewSQLServerRefusals", plan + "ReviewedViewBindsDefinitionDependenciesAndOutput"}},
			{"F10", "generated values, untrusted and disabled constraints", []string{structure, pilot}},
			{"F11", "empty tables, identity, sequence continuation and refusals", []string{cli + "GeneratorsSQLServerDM8", cli + "GeneratorsSQLServerDM8SequenceOnly", catalog + "SQLServerGenerators", plan + "GeneratorGates", pilot}},
			{"F12", "override bytes, grammar, mapping and plan edits", []string{cli + "ViewsSQLServerDM8ReviewedPackage", plan + "ReviewedViewBindsDefinitionDependenciesAndOutput", cli + "ScopeSQLServerDM8", resume + "identity_and_ledger/plan_approval", resume + "identity_and_ledger/external_ddl"}},
			{"R-T01", "kill before_claim", []string{resume + "R-T01"}},
			{"R-T02", "kill after_claim", []string{resume + "R-T02"}},
			{"R-T03", "cancel first_row", []string{resume + "R-T03"}},
			{"R-T04", "disconnect before_receipt", []string{resume + "R-T04"}},
			{"R-T05", "disconnect before_commit", []string{resume + "R-T05"}},
			{"R-T06", "forward COMMIT, discard server reply", []string{resume + "R-T06"}},
			{"R-T07", "hold COMMIT, observe lock wait, release and lose reply", []string{resume + "R-T07"}},
			{"R-T08", "reject readable STANDBY before reconciliation", []string{owner + "R-T08_standby"}},
			{"R-T09", "competing controllers", []string{owner + "R-T09_concurrent_controllers", cli + "ApplySQLServerDM8"}},
			{"R-T10", "different run, same namespace", []string{owner + "R-T10_durable_owner"}},
			{"R-T11", "control_loss and delayed orphan_writer", []string{owner + "R-T11_cancel_active_writer", owner + "R-T11_unclaimed_transaction"}},
			{"R-T12", "missing, corrupt or forged cache", []string{resume + "R-T12/missing", resume + "R-T12/corrupt", resume + "R-T12/ahead"}},
			{"R-T13", "DDL before receipt, object substitution", []string{owner + "R-T13_initial_DDL", owner + "R-T13_replaced", structure, cli + "ViewsSQLServerDM8Interrupted"}},
			{"R-T14", "same name and shape, new table ID", []string{owner + "R-T14_recreated_table"}},
			{"R-T15", "interrupted generation and delayed COMMIT", []string{heaps, heaps + "DelayedCommit"}},
			{"R-T16", "EOF before whole-table receipt", []string{heaps}},
			{"R-T17", "discard rename response", []string{heaps}},
			{"R-T18", "revoke audit or change source identity", []string{cli + "EvidenceSQLServerDM8/R-T18", cli + "EvidenceSQLServerDM8/identity"}},
			{"R-T19", "source edit with unchanged count and maximum key", []string{cli + "EvidenceSQLServerDM8/R-T19", verify + "/matching_edits_still_violate_source_epoch"}},
			{"V01", "early EOF and omitted tail", []string{verify + "SourceEOF"}},
			{"V02", "opposite native text sort order under different collations", []string{verify}},
			{"V03", "extra row beyond source range", []string{verify + "/extra_outside_source_range"}},
			{"V04", "changed heap multiplicity", []string{heaps}},
			{"V05", "same count, changed values", []string{verify + "/same_count_changed_case", verify + "/same_count_trimmed_spaces"}},
			{"V06", "independent golden vectors and native SQL", []string{"internal/value.TestCoreGolden", types, pilot}},
			{"V07", "reused driver buffers", []string{"internal/source.TestQueuedRowsOwnReusedBytes"}},
			{"V08", "large value, limits and slow writer", []string{cli + "CaptureSQLServerResources", cli + "ResourcesSQLServerDM8Backpressure", refused}},
			{"V09", "short write, disk quota, interrupted seal and partial manifest", []string{spool + "PublicationFailureLeavesNoSealedManifest", cli + "CaptureSQLServerResourcesFileBudget", exports}},
			{"V10", "missing, swapped, corrupt and duplicate blocks", []string{exports, exports + "TableSpool", spool + "CompleteInventoryAndNonceDomain"}},
			{"V11", "paths, links, lengths and excess decompression", []string{spool + "PublicationFailureLeavesNoSealedManifest", spool + "CompleteInventoryAndNonceDomain", spool + "BlockTypedRoundTrip"}},
			{"V12", "sensitive markers in CLI, public reports and encrypted files", []string{cli + "InspectPlanSQLServer", cli + "DM8ReleaseExcludesFaults", exports, pilot}},
			{"V13", "wrong key, replacement and authenticated nonce reuse", []string{exports, spool + "SealRejectsRepeatedAuthenticatedNonces", spool + "SealAuditsPendingManifestInLaterWindow"}},
			{"V14", "sampled is never ready", []string{verify + "Sampled"}},
			{"V15", "WRITES_OPEN rejects migration writes between two application inserts", []string{cli + "MigrateSQLServerDM8", cli + "CleanupSQLServerDM8", cli + "GeneratorsSQLServerDM8", pilot}},
		},
	}
}
