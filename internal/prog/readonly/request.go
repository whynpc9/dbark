package readonly

import (
	"reflect"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/value"
)

// Request is immutable after the local checks. Only an authenticated approval
// and a fresh catalog check can turn it into an execution side.
type Request struct {
	binding  Binding
	schemas  []string
	contract difftest.Contract
	inline   bool
	calls    []string
}

// Prepare performs no I/O. Reject missing evidence before resolving any DSN.
func Prepare(run, plan string, inv inventory.Inventory, in workspace.Inputs, k *difftest.Contract, suite difftest.Suite) (Request, error) {
	if k == nil || run == "" || !digest(plan) || !digest(suite.Hash) || len(suite.Cases) == 0 || len(suite.Findings) != 0 || len(k.Tables) != 0 ||
		in[workspace.InTests] != suite.Hash || in[workspace.InTestRules] != difftest.Rules || in[workspace.InTarget] != k.TargetSHA256 {
		return Request{}, ErrSuite
	}
	g, err := closure(inv, k.StableID)
	if err != nil {
		return Request{}, err
	}
	o, _ := inv.Find(k.StableID)
	if o.Definition.SHA256 != in[workspace.InSource] || !matches(inv.Source.Kind, o, k) {
		return Request{}, ErrImpure
	}
	r := Request{contract: *k, schemas: slices.Clone(inv.Source.Schemas), inline: o.Kind == inventory.InlineTableFunction}
	r.contract.Parameters = slices.Clone(k.Parameters)
	r.contract.Outline = nil // no later execution decision relies on a mutable outline
	for _, c := range suite.Cases {
		sum, err := r.callDigest(difftest.Call{Arguments: c.Arguments, Omitted: c.Omitted, Rows: c.Rows})
		if err != nil {
			return Request{}, ErrSuite
		}
		r.calls = append(r.calls, sum)
	}
	// Exclude the independent twin and any later approval or result. Repeating
	// a test must not change its own authorization.
	inputs := workspace.Inputs{}
	for _, key := range []string{workspace.InSource, workspace.InOutline, workspace.InContext, workspace.InTarget, workspace.InDisposition,
		workspace.InProfile, workspace.InLintRules, workspace.InSandbox, workspace.InObject, workspace.InDependencies,
		workspace.InTests, workspace.InTestRules, workspace.InWaivers} {
		inputs[key] = in[key]
	}
	b := Binding{FormatVersion: ApprovalVersion, Rules: Rules, RunID: run, PlanHash: plan, StableID: k.StableID, Kind: inv.Source.Kind,
		Definition: o.Definition.SHA256, SuiteHash: suite.Hash, Cases: len(r.calls), TimeoutMS: difftest.CallTimeout.Milliseconds()}
	b.ClosureHash, err = g.hash()
	if err != nil {
		return Request{}, ErrImpure
	}
	b.InputsHash, _ = artifact.Hash(inputs)
	b.CallsHash, _ = artifact.Hash(r.calls)
	r.binding = b
	return r, nil
}

func matches(kind string, o inventory.Object, k *difftest.Contract) bool {
	result := o.Signature.Returns
	if kind == source.SQLServer && o.Kind == inventory.InlineTableFunction && len(o.Signature.Columns) == 1 && o.Signature.Columns[0].Name != "" {
		result = &o.Signature.Columns[0]
	}
	if result == nil || k.Schema != o.Schema || k.Name == "" || k.Outline == nil || k.Outline.Status != outline.Complete ||
		k.Outline.SourceSHA256 != o.Definition.SHA256 || k.Outline.Object.Kind != o.Kind ||
		len(k.Parameters) != len(o.Signature.Parameters) || !reflect.DeepEqual(k.Returns.Column, result.Column()) {
		return false
	}
	if kind == source.SQLServer && k.Name != o.Name || kind == source.Postgres && o.QualifiedName != catalog.QuotePostgres(k.Schema)+"."+catalog.QuotePostgres(k.Name) {
		return false
	}
	for i, p := range o.Signature.Parameters {
		if !reflect.DeepEqual(k.Parameters[i].Column, p.Column()) || k.Parameters[i].HasDefault != p.HasDefault {
			return false
		}
	}
	return true
}

func (r Request) callDigest(c difftest.Call) (string, error) {
	if len(c.Rows) != 0 || len(c.Arguments) != len(r.contract.Parameters) || len(c.Omitted) != len(c.Arguments) {
		return "", ErrSuite
	}
	// JSON alone does not distinguish e.g. int64(7) and float64(7).
	for i, f := range r.contract.Parameters {
		t, err := value.Describe(f.Column)
		t.Nullable = true
		if err != nil || t.Check(c.Arguments[i]) != nil || c.Omitted[i] && (!f.HasDefault || c.Arguments[i] != nil) {
			return "", ErrSuite
		}
	}
	c.Rows = nil
	return artifact.Hash(c)
}

// Check compares the approved inputs without accessing a credential. The
// server and login must additionally match on the executing transaction.
func (r Request) Check(data []byte) (Approval, error) {
	a, err := Decode(data)
	b := r.binding
	b.IdentityHash = a.IdentityHash
	if err != nil || b != a.Binding {
		return Approval{}, ErrApproval
	}
	return a, nil
}
