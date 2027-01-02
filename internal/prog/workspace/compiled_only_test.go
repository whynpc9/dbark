package workspace

import "testing"

func TestUntestedApprovalCannotTurnAFailureIntoAPass(t *testing.T) {
	for _, reason := range []string{"explicit", "missing decision", "cases", "old result", "production", "failed test", "old test", "unapproved", "wrong mode", "changed scope"} {
		t.Run(reason, func(t *testing.T) {
			in := Inputs{InTarget: "draft", InVerificationMode: "compiled_only", InConsents: "signed separately", InApprovalRules: "3"}
			switch reason {
			case "missing decision":
				delete(in, InConsents)
			case "cases":
				in[InTests] = "suite"
			case "old result":
				in[InResult] = "report"
			case "production":
				in[InReadonlyApproval] = "authorization"
			case "wrong mode":
				in[InVerificationMode] = "tested"
			}
			e := map[string]Evidence{}
			for _, name := range []string{"lint", "compile", "approve", "deploy", "verify"} {
				e[name] = Evidence{Inputs: StageInputs(name, in), Passed: true}
			}
			switch reason {
			case "failed test", "old test":
				e["test"] = Evidence{Inputs: StageInputs("test", in), Passed: reason == "old test"}
			case "unapproved":
				delete(e, "approve")
			case "changed scope":
				in[InConsents] = "different approval"
			}
			state, _ := derive(e, in)
			if reason == "explicit" {
				if state != VerifiedAfterDeploy || e["test"].Passed {
					t.Fatal("explicit opt-in must have no synthetic test")
				}
			} else if state.Reached(Approved) {
				t.Fatal("an invalid opt-in reached approval")
			}
		})
	}
}
