package readonly

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/source"
)

// ApprovalVersion covers the signed permission to call one entry point.
// This is a separate decision from accepting test results for deployment.
const ApprovalVersion = 1

type Binding struct {
	FormatVersion int    `json:"format_version"`
	Rules         string `json:"rules"`
	RunID         string `json:"prog_run_id"`
	StableID      string `json:"stable_id"`
	PlanHash      string `json:"plan_hash"`
	Kind          string `json:"source_kind"`
	IdentityHash  string `json:"source_identity_hash"`
	Definition    string `json:"source_def_hash"`
	ClosureHash   string `json:"source_closure_hash"`
	InputsHash    string `json:"inputs_hash"`
	SuiteHash     string `json:"test_suite_hash"`
	CallsHash     string `json:"calls_hash"`
	Cases         int    `json:"cases"`
	Repetitions   int    `json:"executions_per_case"`
	TimeoutMS     int64  `json:"statement_timeout_ms"`
}

func (b Binding) valid() bool {
	if b.FormatVersion != ApprovalVersion || b.Rules != Rules || b.RunID == "" ||
		(b.Kind != source.SQLServer && b.Kind != source.Postgres) ||
		b.Cases <= 0 || b.Repetitions != difftest.Repetitions || b.TimeoutMS != difftest.CallTimeout.Milliseconds() {
		return false
	}
	for _, field := range []string{b.StableID, b.PlanHash, b.IdentityHash, b.Definition, b.ClosureHash, b.InputsHash, b.SuiteHash, b.CallsHash} {
		if !digest(field) {
			return false
		}
	}
	return true
}

type Decision struct {
	Binding
	Approver   string    `json:"approver"`
	Reason     string    `json:"reason"`
	ApprovedAt time.Time `json:"approved_at"`
	Method     string    `json:"method"`
	PublicKey  []byte    `json:"public_key"`
}

type Approval struct {
	Decision
	Signature []byte `json:"signature"`
}

func (d Decision) message() ([]byte, error) {
	if !d.valid() || d.Method != "tty" || d.ApprovedAt.IsZero() || len(d.PublicKey) != ed25519.PublicKeySize ||
		!plain(d.Approver, 128) || !plain(d.Reason, 1000) {
		return nil, ErrApproval
	}
	return json.Marshal(struct {
		Domain string
		Decision
	}{"dbark/prog/production-readonly/v1", d})
}

func plain(s string, n int) bool {
	return s != "" && len(s) <= n && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

// The trust anchor comes from the operator's environment, never the workspace.
func key(env, run string) (ed25519.PrivateKey, error) {
	seed, err := artifact.Secret(env, "prog-production-readonly", run)
	if err != nil {
		return nil, ErrApproval
	}
	defer clear(seed)
	return ed25519.NewKeyFromSeed(seed), nil
}

// Confirm signs the exact binding rechecked after the interactive prompt.
func (b Binding) Confirm(env, approver, reason string) ([]byte, error) {
	k, err := key(env, b.RunID)
	if err != nil {
		return nil, err
	}
	defer clear(k)
	d := Decision{b, approver, reason, time.Now().UTC(), "tty", k.Public().(ed25519.PublicKey)}
	msg, err := d.message()
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(Approval{d, ed25519.Sign(k, msg)}, "", "  ")
	return append(data, '\n'), err
}

// Decode checks the document for offline review. Only Open authenticates
// its signer with the independent run key before dialing the source.
func Decode(data []byte) (Approval, error) {
	var a Approval
	if len(data) > 16<<10 || artifact.Decode(data, &a) != nil {
		return Approval{}, ErrApproval
	}
	msg, err := a.message()
	if err != nil || !ed25519.Verify(a.PublicKey, msg, a.Signature) {
		return Approval{}, ErrApproval
	}
	return a, nil
}

func (a Approval) trusted(env string) bool {
	k, err := key(env, a.RunID)
	if err != nil {
		return false
	}
	defer clear(k)
	return k.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(a.PublicKey))
}
