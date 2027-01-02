package cli

import (
	"maps"
	"runtime"
	"runtime/debug"
	"slices"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/verify"
)

// Set by the release build. Ordinary builds retain the Go module version.
var releaseVersion string

type build struct {
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Revision  string `json:"revision,omitempty"`
	Modified  bool   `json:"modified"`
}

type versionResult struct {
	Result
	Version   string         `json:"version"`
	Build     *build         `json:"build,omitempty"`
	Adapters  []string       `json:"adapters"`
	Protocols map[string]int `json:"protocols,omitempty"`
}

func versionInfo(verbose bool) versionResult {
	v := versionResult{
		Result: Result{Status: "version"}, Version: "dev", Adapters: []string{"sqlserver", "postgresql"},
	}
	v.Adapters = append(v.Adapters, slices.Sorted(maps.Keys(adapters))...)
	b := &build{GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Version != "" && info.Main.Version != "(devel)" {
			v.Version = info.Main.Version
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				b.Revision = s.Value
			case "vcs.modified":
				b.Modified = s.Value == "true"
			}
		}
	}
	if releaseVersion != "" {
		v.Version = releaseVersion
	}
	if verbose {
		v.Build = b
		v.Protocols = map[string]int{"cli": 1, "config": 1, "inventory": catalog.FormatVersion, "plan": plan.FormatVersion, "deferred_triggers": plan.DeferredTriggerVersion, "capture": capture.FormatVersion, "package": spool.Version, "run": load.FormatVersion, "recovery": load.RecoveryVersion, "canonical": 2, "postgresql_canonical": 3, "postgresql_inventory": catalog.PostgresStructureVersion, "postgresql_plan": plan.PostgresStructureVersion, "cross_plan": plan.CrossVersion, "oceanbase_plan": plan.OceanBaseVersion, "verify": verify.FormatVersion,
			"outline": outline.FormatVersion, "prog_inventory": inventory.FormatVersion, "prog_triage": triage.FormatVersion, "prog_exclusions": triage.ExclusionVersion,
			"prog_workspace": workspace.FormatVersion, "prog_context": progctx.FormatVersion, "prog_samples": samples.FormatVersion, "prog_lint": lint.ReportVersion, "prog_compile": sandbox.CompileVersion, "prog_sandbox": sandbox.RegistryVersion, "prog_status": StatusVersion,
			"prog_prereq": bundle.PrereqVersion, "prereq_inventory": catalog.PrereqVersion, "prereq_plan": plan.PrereqVersion, "prereq_verify": verify.PrereqVersion,
			"prog_plan": deploy.PlanVersion, "prog_deployment": deploy.ProofVersion, "prog_report": deploy.ReportVersion,
			"prog_review": review.DocumentVersion, "prog_approval": review.Version, "prog_provenance": review.ProvenanceVersion,
			"prog_disposition": disposition.FormatVersion, "prog_difference_catalog": disposition.CatalogVersion, "prog_consents": disposition.ConsentVersion, "prog_scalar_case": difftest.ScalarCaseVersion,
			"prog_case": difftest.CaseVersion, "prog_procedure_case": difftest.ProcedureCaseVersion, "prog_trigger_case": difftest.TriggerCaseVersion, "prog_test": difftest.ReportVersion, "prog_diagnosis": difftest.DiagnosisVersion, "prog_waivers": difftest.WaiverVersion, "prog_twin": twin.RegistrationVersion,
			"prog_difftest_rules": difftest.RulesVersion, "prog_readonly_approval": readonly.ApprovalVersion}
	}
	return v
}
