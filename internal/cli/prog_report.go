package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/queue"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Do not promote cached labels to evidence. The queue can check local
// consistency offline. Only a deployment checks signer trust and the ledger.
func (s *subject) decision(e *queue.Entry) error {
	u, err := s.approvedUnit(nil)
	if err != nil {
		return err
	}
	e.ReviewHash, e.Conditions = u.ReviewHash, u.Conditions
	if !e.State.Reached(workspace.Deployed) {
		return nil
	}
	var r deploy.Receipt
	if s.space.Result("deploy", &r) != nil || r.Verified || r.FormatVersion != deploy.ReportVersion || r.RunID == "" ||
		!review.Digest(r.PlanHash) || r.StableID != u.StableID || r.ApprovalHash != u.ApprovalHash || r.ReviewHash != u.ReviewHash || r.PhysicalID <= 0 {
		return artifact.ErrInvalid
	}
	if e.State == workspace.VerifiedAfterDeploy {
		var verified deploy.Receipt
		r.Verified = true
		if s.space.Result("verify", &verified) != nil || verified != r {
			return artifact.ErrInvalid
		}
	}
	e.DeploymentRun, e.DeploymentPlan = r.RunID, r.PlanHash
	return nil
}

func programOutcome(e queue.Entry) deploy.Object {
	o := programObject(e.Item)
	if !e.Invalid && e.ReviewHash != "" && e.Conditions.Valid() {
		o.ReviewHash, o.Mode, o.Warning = e.ReviewHash, e.Conditions.Mode, e.Conditions.Warning
		o.CatalogVersion, o.Differences = e.Conditions.Catalog, e.Conditions.Differences
	}
	switch {
	case e.Invalid:
		o.Final, o.Pending = deploy.Blocked, []string{"invalid_files"}
	case e.State == workspace.Compiled && e.Conditions.Mode == disposition.CompiledOnly:
		o.Pending = []string{"compiled_only_approval_pending"}
	case e.State == workspace.Tested && len(e.PendingStrategies) > 0:
		o.Pending = []string{"testing_strategy_pending"}
	case e.State == workspace.VerifiedAfterDeploy:
		o.AfterVerification()
	case e.State == workspace.Deployed:
		o.Pending = []string{"post_deployment_verification"}
	case e.State == workspace.Approved:
		o.Pending = []string{"deployment_pending"}
	}
	return o
}

type programReport struct {
	FormatVersion int                     `json:"format_version"`
	Status        string                  `json:"status"`
	PlanHash      string                  `json:"plan_hash"`
	RunID         string                  `json:"run_id,omitempty"`
	Complete      bool                    `json:"inventory_complete"`
	States        map[workspace.State]int `json:"states"`
	Queue         map[queue.Place]int     `json:"queue"`
	Progress      []statusItem            `json:"items"`
	Programs      deploy.Checklist        `json:"programmability"`
}

// The report covers the whole triage, even objects for which no workspace
// was made. Mixed runs cannot be presented as one successful deployment.
func (c *progCall) saveProgramReport(root *workspace.Root) (programReport, error) {
	v, err := c.survey(root)
	if err != nil {
		return programReport{}, err
	}
	r := programReport{FormatVersion: deploy.ReportVersion, Status: "prog_report", PlanHash: root.PlanHash, Complete: root.Inventory.Complete,
		States: map[workspace.State]int{}, Queue: v.counts(), Progress: []statusItem{},
		Programs: deploy.Checklist{FormatVersion: deploy.ReportVersion, ProgRunID: root.RunID, Scope: deploy.VerificationScope, Objects: []deploy.Object{}}}
	for _, id := range v.All() {
		e := v.Entry(id)
		r.States[e.State]++
		if e.DeploymentPlan != "" {
			if r.RunID != "" && (r.RunID != e.DeploymentRun || r.Programs.PlanHash != e.DeploymentPlan) {
				return r, artifact.ErrInvalid
			}
			r.RunID, r.Programs.PlanHash = e.DeploymentRun, e.DeploymentPlan
		}
		r.Progress = append(r.Progress, c.item(v, id))
		r.Programs.Objects = append(r.Programs.Objects, programOutcome(e))
	}
	slices.SortFunc(r.Programs.Objects, func(a, b deploy.Object) int { return cmp.Compare(a.StableID, b.StableID) })
	r.Programs.ListUntested()
	raw, err := json.MarshalIndent(r, "", "  ")
	if err == nil {
		err = root.SaveReport(append(raw, '\n'))
	}
	return r, err
}

func progReport(c *progCall) int {
	if !c.parse(0, 0) || c.claim != "" {
		return c.misuse()
	}
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	r, err := c.saveProgramReport(root)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, %d objects: %s\n", workspace.ReportFile, len(r.Progress), countText(r.Queue))
	for _, i := range r.Progress {
		fmt.Fprintln(&b, i.text())
	}
	if len(r.Programs.CompiledOnly) != 0 {
		b.WriteString("compiled_only (未经差分测试)\n")
		for _, o := range r.Programs.CompiledOnly {
			fmt.Fprintln(&b, o.StableID)
		}
	}
	b.WriteString("migrated_verified covers only the approved cases and declared coverage")
	code := OK
	if r.Queue[queue.Invalid] != 0 {
		code = Unsafe
	}
	return c.emit(r, b.String(), code)
}
