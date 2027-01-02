export CGO_ENABLED := 0
TAGS ?=
EDITION ?= base
GO := go
ifneq ($(findstring kingbasees,$(TAGS)),)
GO := python3 scripts/with-gokb.py go
endif

.PHONY: build test acceptance integration integration-dm8 integration-transfer integration-recovery integration-evidence integration-resources integration-verify integration-cleanup integration-types integration-transform integration-scope integration-structure integration-generators integration-views integration-prog integration-prog-queue integration-prog-privacy integration-prog-test integration-prog-procedures integration-prog-triggers integration-prog-deploy integration-prog-prereq integration-ownership integration-keyless integration-package integration-kingbasees integration-postgres-kingbasees integration-oceanbase integration-outline cross
build:
	$(GO) build -trimpath -mod=readonly -tags="$(TAGS)" -o bin/ ./cmd/...

test:
	$(GO) test -mod=readonly -tags="$(TAGS)" ./...

# Only the completed acceptance record goes to stdout.
acceptance:
	@$(GO) run -mod=readonly ./internal/cmd/acceptance -route "$(ROUTE)"

baseline:
	@set -eu; umask 077; mkdir -p bin; \
		work=$$(mktemp -d "$(CURDIR)/bin/baseline.XXXXXXXX"); \
		trap 'rm -rf "$$work"' EXIT; \
		DBARK_INTEGRATION=1 DBARK_OCEANBASE_INTEGRATION=1 DBARK_BASELINE_OUT="$$work/report.json" \
		go test -mod=readonly -tags=oceanbase -count=1 -timeout=20m -run '^TestMeasureBaseline$$' -v ./internal/testkit/baseline; \
		mv "$$work/report.json" bin/baseline.json

# Qualification runs the real disposable fixtures. Packaging is offline once
# the locked modules are cached and only accepts the measured binary hashes.
qualify:
	python3 scripts/release.py qualify --edition "$(EDITION)"

release:
	python3 scripts/release.py package --edition "$(EDITION)"

integration:
	DBARK_INTEGRATION=1 go test -mod=readonly -count=1 -timeout=15m -v ./...

integration-dm8:
	DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v ./...

integration-transfer:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestApplySQLServerDM8 ./cmd/dbark

integration-recovery:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestResumeSQLServerDM8 ./cmd/dbark

integration-resources:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestCaptureSQLServerResources|TestResourcesSQLServerDM8' ./cmd/dbark

integration-evidence:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestCaptureSQLServerEvidence|TestEvidenceSQLServerDM8' ./cmd/dbark

integration-keyless:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestKeylessSQLServerDM8 ./cmd/dbark

integration-package:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestPackageSQLServerDM8 ./cmd/dbark

integration-ownership:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestOwnershipSQLServerDM8 ./cmd/dbark

integration-verify:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestVerifySQLServerDM8 ./cmd/dbark

integration-cleanup:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestCleanupSQLServerDM8|TestMigrateSQLServerDM8|TestGeneratorsSQLServerDM8$$' ./cmd/dbark

integration-types:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestTypesSQLServerDM8 ./cmd/dbark

integration-transform:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run TestTransformSQLServerDM8 ./cmd/dbark

integration-scope:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestSQLServerVisibilityAndDependencies|TestScopeSQLServerDM8' ./internal/catalog ./cmd/dbark

integration-structure:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestStructureSQLServerDM8|TestSQLServerStructure' ./internal/catalog ./cmd/dbark

integration-generators:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestGeneratorsSQLServerDM8|TestSQLServerGenerators' ./internal/catalog ./cmd/dbark

integration-views:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestViewsSQLServerDM8|TestViewSQLServerRefusals|TestSQLServerViewMessages' ./internal/plan ./internal/source ./cmd/dbark

integration-outline:
	DBARK_INTEGRATION=1 go test -mod=readonly -count=1 -timeout=10m -v -run 'TestCatalog|TestServerLexing' ./internal/outline

# Inspect to compile of dbark prog, and the adapter checks of its sandbox.
integration-prog:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestProg|TestInspectSQLServerPrograms' ./internal/prog/inventory ./cmd/dbark

# Two agents share one prog directory and one DM8 sandbox.
integration-prog-queue:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestProgQueue|TestProgLocks' ./cmd/dbark

# Secret scan, sensitive real-sample workspaces, and sandbox corpus denial.
integration-prog-privacy:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestProgPrivacySQLServer|TestProgSandboxCorpusDM8' ./cmd/dbark

# Differential tests: the mutation corpus, every value type and the gates.
integration-prog-test:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run 'TestDifftest|TestCasesLeaveNoTrace' ./internal/prog/twin ./cmd/dbark

# Keep native error calibration, differential tests, and releases on separate fixtures.
integration-prog-procedures:
	DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=5m -parallel=1 -v -run '^TestProgramConstraintCodesDM8$$' ./internal/target/dm8
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -parallel=1 -v -run '^TestProcedureSQLServerDM8$$' ./cmd/dbark
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -parallel=1 -v -run '^TestDeployPrograms(Procedures|UntestedWithoutTwin)$$' ./cmd/dbark

# SQL Server and DM8 are disposable loopback fixtures. Keep at most
# one pair alive and include catalog probes and the data-phase deferral.
integration-prog-triggers:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -p=1 -parallel=1 -timeout=25m -v -run '^TestTrigger' ./internal/plan ./internal/prog/twin ./internal/target/dm8 ./cmd/dbark

integration-prog-prereq:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -p=1 -parallel=1 -timeout=12m -v -run 'TestPrereq' ./cmd/dbark ./internal/target/dm8

# One disposable pair. Agent submissions never receive fixture credentials.
.PHONY: integration-prog-benchmark
integration-prog-benchmark:
	DBARK_PROG_BENCH=1 DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -parallel=1 -timeout=15m -v -run '^TestSkillBenchmarkSQLServerDM8$$' ./cmd/dbark

# Five serial fixture pairs for approval replay, DDL recovery and full verification.
integration-prog-deploy:
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -parallel=1 -timeout=20m -v -run 'TestDeployPrograms' ./cmd/dbark

# Dedicated source guards, and an approved SQL Server to DM8 test.
.PHONY: integration-prog-readonly
integration-prog-readonly:
	DBARK_INTEGRATION=1 go test -mod=readonly -count=1 -timeout=4m -v -run '^TestReadonly' ./internal/prog/readonly
	DBARK_INTEGRATION=1 DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v -run '^TestReadonly' ./cmd/dbark

integration-kingbasees:
	DBARK_KINGBASEES_INTEGRATION=1 python3 scripts/with-gokb.py go test -tags=kingbasees -mod=readonly -count=1 -timeout=10m -v ./cmd/adapter-probe ./internal/target/sqlprobe

integration-postgres-kingbasees:
	DBARK_INTEGRATION=1 DBARK_KINGBASEES_INTEGRATION=1 python3 scripts/with-gokb.py go test -tags=kingbasees -mod=readonly -count=1 -timeout=15m -v -run 'TestPostgresKingbase' ./cmd/dbark ./internal/target/kingbase

integration-oceanbase:
	DBARK_OCEANBASE_INTEGRATION=1 go test -tags=oceanbase -mod=readonly -count=1 -timeout=10m -v ./cmd/adapter-probe ./internal/target/sqlprobe

cross:
	@set -e; for os in linux windows darwin; do \
		for arch in amd64 arm64; do \
			echo "Building $$os/$$arch"; \
			GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -mod=readonly -tags="$(TAGS)" -o bin/$$os-$$arch/ ./cmd/...; \
		done; \
	done
	$(GO) run -mod=readonly -tags="$(TAGS)" ./internal/cmd/probe-builds > bin/probe-builds.json
