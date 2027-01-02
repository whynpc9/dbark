package bundle

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

const PrereqVersion = 1
const BeforeTables = "before_control_tables"

// Function is the signed INT -> INT subset. Arity includes all inputs,
// even those with defaults. Call sites may not rely on implicit arguments.
// This format is independent of after-full deployment and cannot represent
// a compilation-only approval.
type Function struct {
	StableID       string                 `json:"stable_id"`
	Kind           string                 `json:"kind"`
	Name           string                 `json:"target_name"`
	Needs          []string               `json:"depends_on"`
	TargetSQLHash  string                 `json:"target_sql_hash"`
	ReviewHash     string                 `json:"review_hash"`
	ApprovalHash   string                 `json:"approval_hash"`
	Signer         string                 `json:"signer_sha256"`
	Approver       string                 `json:"approver"`
	Method         string                 `json:"approval_method"`
	ReadbackHash   string                 `json:"readback_hash"`
	Conditions     disposition.Conditions `json:"release_conditions"`
	TestSuiteHash  string                 `json:"test_suite_hash"`
	TestResultHash string                 `json:"test_result_hash"`
	Arity          int                    `json:"arity"`
	Deterministic  bool                   `json:"deterministic"`
	ForCalculate   bool                   `json:"for_calculate"`
}

type Specification struct {
	FormatVersion  int        `json:"format_version"`
	Phase          string     `json:"phase"`
	RunID          string     `json:"prog_run_id"`
	BasePlanHash   string     `json:"base_plan_hash"`
	InventoryHash  string     `json:"prog_inventory_hash"`
	TriageHash     string     `json:"triage_hash"`
	ProfileHash    string     `json:"capability_profile_hash"`
	TargetIdentity string     `json:"target_identity"`
	Namespace      string     `json:"namespace"`
	Units          []Function `json:"units"`
	DAG            []string   `json:"dag"`
}

// Prerequisites binds the independently approved inputs, not the hash
// of a future plan. Rebuilding the evidence still requires signer trust.
type Prerequisites struct {
	Specification
	Hash           string `json:"prereq_hash"`
	Authentication string `json:"authentication"`
}

func New(s Specification, keyEnv string) (Prerequisites, error) {
	s.FormatVersion, s.Phase = PrereqVersion, BeforeTables
	s.Units = slices.Clone(s.Units)
	slices.SortFunc(s.Units, func(a, b Function) int { return cmp.Compare(a.StableID, b.StableID) })
	var err error
	s.DAG, err = s.schedule()
	if err != nil {
		return Prerequisites{}, err
	}
	p := Prerequisites{Specification: s}
	p.Hash, err = artifact.Hash(s)
	if err != nil {
		return Prerequisites{}, err
	}
	tag, err := p.tag(keyEnv)
	p.Authentication = hex.EncodeToString(tag)
	return p, err
}

func digest(h string) bool { return len(h) == 64 && strings.Trim(h, "0123456789abcdef") == "" }

func (s Specification) schedule() ([]string, error) {
	if s.FormatVersion != PrereqVersion || s.Phase != BeforeTables || s.RunID == "" || s.Namespace == "" ||
		!digest(s.BasePlanHash) || !digest(s.InventoryHash) || !digest(s.TriageHash) || !digest(s.ProfileHash) ||
		!digest(s.TargetIdentity) || len(s.Units) == 0 {
		return nil, artifact.ErrInvalid
	}
	graph := make(map[string][]string, len(s.Units))
	calculation := make(map[string]bool, len(s.Units))
	for i, u := range s.Units {
		if !digest(u.StableID) || i > 0 && s.Units[i-1].StableID >= u.StableID || u.Kind != inventory.ScalarFunction ||
			u.Arity < 0 || u.Name == "" || u.Approver == "" || u.Method != "tty" && u.Method != "ed25519" ||
			!digest(u.Signer) || !digest(u.ApprovalHash) || !digest(u.TargetSQLHash) || !digest(u.ReviewHash) ||
			!u.Conditions.Valid() || u.Conditions.Mode != disposition.Tested || !digest(u.TestSuiteHash) || !digest(u.TestResultHash) ||
			!digest(u.ReadbackHash) || u.Needs == nil || !slices.IsSorted(u.Needs) ||
			len(slices.Compact(slices.Clone(u.Needs))) != len(u.Needs) {
			return nil, artifact.ErrInvalid
		}
		graph[u.StableID] = u.Needs
		calculation[u.StableID] = u.ForCalculate
	}
	for _, u := range s.Units {
		if u.ForCalculate && slices.ContainsFunc(u.Needs, func(id string) bool { return !calculation[id] }) {
			return nil, ErrDependency
		}
	}
	return Schedule(graph)
}

func (p Prerequisites) Valid() bool {
	dag, err := p.schedule()
	if err != nil || !slices.Equal(dag, p.DAG) || !digest(p.Authentication) {
		return false
	}
	h, err := artifact.Hash(p.Specification)
	return err == nil && h == p.Hash
}

func (p Prerequisites) tag(keyEnv string) ([]byte, error) {
	key, err := artifact.Secret(keyEnv, "prog-prereq", p.RunID)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(p.Hash))
	return mac.Sum(nil), nil
}

func (p Prerequisites) Authenticate(keyEnv string) error {
	tag, err := p.tag(keyEnv)
	got, dec := hex.DecodeString(p.Authentication)
	if err != nil || dec != nil || !hmac.Equal(got, tag) || !p.Valid() {
		return artifact.ErrInvalid
	}
	return nil
}

func (p Prerequisites) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	return append(b, '\n'), err
}

func (p Prerequisites) Find(id string) (Function, bool) {
	i, ok := slices.BinarySearchFunc(p.Units, id, func(u Function, id string) int { return cmp.Compare(u.StableID, id) })
	if !ok {
		return Function{}, false
	}
	return p.Units[i], true
}
