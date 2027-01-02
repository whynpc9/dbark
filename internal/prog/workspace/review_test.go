package workspace

import (
	"maps"
	"testing"
)

func TestApprovalRequiresFreshGatesAfterChange(t *testing.T) {
	for _, key := range approvalInputs {
		t.Run(key, func(t *testing.T) {
			r, o := start(t)
			w, err := r.Workspace(o)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			in := Inputs{}
			for _, k := range approvalInputs {
				in[k] = "original"
			}
			for _, stage := range Stages {
				if err := w.Record(stage.Name, true, in, stage.Name); err != nil || w.State != stage.State {
					t.Fatalf("%s: %v %s", stage.Name, err, w.State)
				}
			}
			mut := maps.Clone(in)
			mut[key] = "changed"
			if err := w.Refresh(mut); err != nil || w.State != Drafting || w.Reason != key+"_changed" {
				t.Fatal(w.State, w.Reason, err)
			}
			reopened, err := r.Workspace(o)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if err := reopened.Refresh(in); err != nil || reopened.State != Drafting || len(reopened.Evidence) != 0 {
				t.Fatal("restoring the file revived approval")
			}
		})
	}
}

func TestFailedRerunRevokesApproval(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	in := Inputs{InTarget: "current"}
	for _, stage := range Stages {
		if err := w.Record(stage.Name, true, in, stage.Name); err != nil || w.State != stage.State {
			t.Fatalf("%s: %v %s", stage.Name, err, w.State)
		}
	}
	if err := w.Record("test", false, in, "different"); err != nil || w.State != Drafting || len(w.Evidence) != 0 {
		t.Fatal("failed retest kept old evidence", w.State, err)
	}
}
