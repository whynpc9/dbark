package deploy

import "slices"

const ReportVersion = 1

// Checklist is the public part shared by the workspace and independent
// verification. A successful scan only closes items in this deployment.
type Checklist struct {
	FormatVersion int      `json:"format_version"`
	ProgRunID     string   `json:"prog_run_id"`
	PlanHash      string   `json:"prog_plan_hash"`
	Scope         string   `json:"verification_scope"`
	Objects       []Object `json:"objects"`
}

const VerificationScope = "approved_cases_and_declared_coverage_only"

func (p Plan) Checklist(verified bool) *Checklist {
	c := &Checklist{ReportVersion, p.RunID, p.Hash, VerificationScope, slices.Clone(p.Objects)}
	for i, o := range c.Objects {
		if o.ReviewHash == "" {
			continue
		}
		if verified {
			c.Objects[i].Final = Verified
			c.Objects[i].Pending = []string{}
		} else {
			c.Objects[i].Pending = []string{"post_deployment_verification"}
		}
	}
	return c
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
