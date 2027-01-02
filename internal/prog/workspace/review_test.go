package workspace

import (
	"maps"
	"reflect"
	"testing"
)

func TestReportsWithoutSourceBindingNeedNewEvidence(t *testing.T) {
	in := Inputs{InTarget: "draft", InTwin: "twin", InSourceSide: "source_twin"}
	evidence := map[string]Evidence{}
	for _, g := range Stages {
		old := g.bind(in)
		delete(old, InSourceSide)
		delete(old, InReadonlyApproval)
		evidence[g.Name] = Evidence{Passed: true, Inputs: old}
		if g.State != Tested && g.State != Approved {
			continue
		}
		want := Compiled
		if g.State == Approved {
			want = Drafting
		}
		if state, reason := derive(evidence, in); state != want || reason != "source_side_changed" {
			t.Fatal("old test or decision survived", state, reason)
		}
	}
}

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

func TestSourceReinitAfterApprovalKeepsDraftUsable(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{InTarget: "target", InSource: "old"}
	for _, g := range Stages {
		if err := w.Record(g.Name, true, in, g.Name); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	next, err := Publish(r.Dir, sample(t, "v2", "f", "g"))
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := next.Triaged(); err != nil {
		t.Fatal(err)
	}
	newObject, err := next.Find(o.StableID)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := next.Workspace(newObject)
	if err != nil {
		t.Fatal(err)
	}
	if err := stale.Assess(in); err != nil || stale.State != Drafting || stale.Workable() != ErrStale {
		t.Fatal("stale approval survived", err, stale.State)
	}
	stale.Close()
	if _, err := next.Init(newObject, draft("2")); err != nil {
		t.Fatal(err)
	}
	current, err := next.Workspace(newObject)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	in[InSource] = "new"
	if err := current.Refresh(in); err != nil || current.Workable() != nil || current.State != Drafting || len(current.Evidence) != 0 {
		t.Fatal("fresh draft not usable", err, current.State, current.Reason)
	}
}

func TestV3PrivacyAndClaimSurviveReviewUpgrade(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	h, token := NewHolder("holder", "host")
	m := w.seal.manifest
	m.FormatVersion, m.Holder = 3, &h
	if err := w.seal.publish(&m); err != nil {
		t.Fatal(err)
	}
	before := w.ReviewPrivacy()
	w.Close()
	w, err = r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	if w.seal.FormatVersion != 3 || w.Admit(token) != nil || !reflect.DeepEqual(w.ReviewPrivacy(), before) {
		t.Fatal("version 3 metadata changed on read")
	}
	if err := w.Review([]byte("{}"), []byte("review")); err != nil {
		t.Fatal(err)
	}
	w.Close()
	w, err = r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.seal.FormatVersion != FormatVersion || w.Admit(token) != nil || !reflect.DeepEqual(w.ReviewPrivacy(), before) {
		t.Fatal("privacy or claim lost on upgrade")
	}
}
