package deploy

import (
	"slices"

	"github.com/whynpc9/dbark/internal/prog/disposition"
)

const ReportVersion = 2

// Checklist is the public part shared by the workspace and independent
// verification. A successful scan only closes items in this deployment.
type Checklist struct {
	CompiledOnly  []Object `json:"compiled_only"`
	FormatVersion int      `json:"format_version"`
	ProgRunID     string   `json:"prog_run_id"`
	PlanHash      string   `json:"prog_plan_hash"`
	Scope         string   `json:"verification_scope"`
	Objects       []Object `json:"objects"`
}

const VerificationScope = "approved_cases_and_declared_coverage_only"

func (p Plan) Checklist(verified bool) *Checklist {
	c := &Checklist{FormatVersion: ReportVersion, ProgRunID: p.RunID, PlanHash: p.Hash, Scope: VerificationScope, Objects: slices.Clone(p.Objects)}
	for i, o := range c.Objects {
		if o.ReviewHash == "" {
			continue
		}
		if verified {
			c.Objects[i].AfterVerification()
		} else {
			c.Objects[i].Pending = []string{"post_deployment_verification"}
		}
	}
	c.ListUntested()
	return c
}

// AfterVerification refers to the deployment and catalog checks. A checked
// physical object is not proof that untested behavior matched the source.
func (o *Object) AfterVerification() {
	if o.ReviewHash == "" || o.CatalogVersion != disposition.CatalogVersion {
		return
	}
	switch {
	case o.Mode == disposition.Tested && o.Warning == "":
		o.Final, o.Pending = Verified, []string{}
	case o.Mode == disposition.CompiledOnly && o.Warning == disposition.Untested && len(o.Differences) == 0:
		o.Final, o.Pending = disposition.CompiledOnly, []string{}
	}
}

// ListUntested is shared by the workspace report and independent verifier.
func (c *Checklist) ListUntested() {
	c.CompiledOnly = []Object{}
	for _, o := range c.Objects {
		if o.Final == disposition.CompiledOnly {
			c.CompiledOnly = append(c.CompiledOnly, o)
		}
	}
}

// Receipt is a workspace copy for progress reporting. Only the protected
// run evidence and live ledger may authorize a new verification.
type Receipt struct {
	FormatVersion int    `json:"format_version"`
	RunID         string `json:"run_id"`
	PlanHash      string `json:"prog_plan_hash"`
	StableID      string `json:"stable_id"`
	ReviewHash    string `json:"review_hash"`
	ApprovalHash  string `json:"approval_hash"`
	PhysicalID    int64  `json:"physical_id"`
	Verified      bool   `json:"verified_after_deploy"`
}
