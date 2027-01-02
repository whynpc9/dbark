package progbench

import "testing"

func TestFiringBindsBothMembersInOneTrial(t *testing.T) {
	for _, route := range []string{"tsql-to-dm8", "tsql-to-kingbase", "plpgsql-to-dm8", "plpgsql-to-kingbase"} {
		t.Run(route, func(t *testing.T) {
			m := sampleManifest(route)
			task := m.Tasks[0]
			trial := hash("trial")
			public := Files{"source.sql": []byte("root")}
			draft := Files{"target.sql": []byte("translated"), "tests/dml.yaml": []byte("suite")}
			gate := passed()
			gate.SuiteHash = draft.SuiteHash()
			src := Binding{StableID: hash("trigger"), TableID: hash("host")}
			dst := Binding{StableID: hash("target trigger"), TableID: hash("target host")}
			proof := Firing{Trial: trial, Settings: hash("settings"), MaxAffected: 2, Suite: gate.SuiteHash, Result: gate.ResultHash,
				Trigger: MemberProof{Trial: trial, SourceID: src.StableID, TargetID: dst.StableID, Definition: hash("root"), Translation: hash("translated"), Readback: hash("readback"), Dependencies: hash("deps"), Coverage: hash("coverage")}}
			fn := MemberProof{Trial: trial, Dependencies: hash("fn deps"), Coverage: hash("fn coverage")}
			if task.Function != "" {
				src.FunctionID = hash("fn src")
				public["trigger_function/source.sql"] = []byte("function")
				fn.SourceID, fn.Definition = src.FunctionID, hash("function")
				proof.Function = &fn
			}
			if m.NeedsTargetFunction(task) {
				dst.FunctionID = hash("fn dst")
				draft["trigger_function/target.sql"] = []byte("translated function")
				fn.TargetID, fn.Translation, fn.Readback = dst.FunctionID, hash("translated function"), hash("fn readback")
				proof.Function = &fn
			}
			proof.Source, proof.Target = src, dst
			seal := func(p Firing) string {
				sum, err := p.Seal(m, task, trial, src, dst, public, draft, gate)
				if err != nil {
					return ""
				}
				return sum
			}
			original := seal(proof)
			if original == "" {
				t.Fatal("current pair rejected")
			}
			for _, edit := range []func(*Firing){
				func(p *Firing) { p.MaxAffected = 1 },
				func(p *Firing) { p.Trigger.Trial = hash("old") },
				func(p *Firing) { p.Trigger.Coverage = "" },
				func(p *Firing) { p.Source.TableID = hash("other") },
				func(p *Firing) { p.Target.FunctionID = hash("unrelated") },
				func(p *Firing) { p.Result = hash("other result") },
				func(p *Firing) { p.Settings = "" },
				func(p *Firing) { p.Trigger.Readback = "" },
			} {
				bad := proof
				edit(&bad)
				if seal(bad) != "" {
					t.Fatal("incoherent trial")
				}
			}
			if proof.Function != nil {
				bad := proof
				bad.Function = nil
				if seal(bad) != "" {
					t.Fatal("missing function")
				}
				old := fn
				old.Trial = hash("old")
				bad.Function = &old
				if seal(bad) != "" {
					t.Fatal("stale function trial")
				}
				old = fn
				old.Dependencies = hash("different dependency closure")
				if seal(bad) == original {
					t.Fatal("changed function dependencies")
				}
				old = fn
				old.TargetID = hash("other")
				if seal(bad) != "" {
					t.Fatal("rebound function")
				}
			}
			if m.NeedsTargetFunction(task) {
				draft["trigger_function/target.sql"] = []byte("new translation")
				if seal(proof) != "" {
					t.Fatal("new function reused stale evidence")
				}
			}
		})
	}
}
