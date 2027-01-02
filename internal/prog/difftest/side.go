package difftest

import (
	"context"
	"time"
)

// CallTimeout bounds one call of the function on one side.
const CallTimeout = 5 * time.Second

// Call is one case as both sides receive it. Values are in the comparison
// domain of the source declaration: int64, bool, float64, string for decimals
// and text, []byte, time.Time, or nil for NULL.
type Call struct {
	Arguments []any
	Omitted   []bool
	Rows      [][][]any // per contract table
	DML       []DML     `json:"dml,omitempty"` // one transaction, individual measured statements
}

// Error categories shared by both servers. Each side maps its own codes.
const (
	Constraint  = "constraint_violation"
	DivideZero  = "divide_by_zero"
	Conversion  = "conversion_failed"
	Overflow    = "numeric_overflow"
	Truncation  = "string_truncation"
	Domain      = "invalid_argument"
	Cardinality = "too_many_rows"
	NoData      = "no_data_found"
	UserRaised  = "user_raised"
	Permission  = "permission"
	OtherError  = "other"
)

type Failure struct {
	Category string
	Code     string
	Message  string // can quote values, for the private report only
}

// Result is what one way of calling the function did. Exactly one of the
// following holds: a value, a failure, a timeout, or a value that this side
// returned but that the comparison type cannot hold.
type Result struct {
	Procedure *Effects
	Value     any
	Failure   *Failure
	Timeout   bool
	Invalid   bool
}

// Outcome is one execution in its own transaction. Arguments and Rows were
// read back from the server, so that a silent change before the call is not
// taken for a difference of the function.
type Outcome struct {
	Arguments []any
	Rows      [][][]any
	// Setup is set if the fixture or the arguments were refused.
	Setup *Failure
	// Results has one entry per way of calling, in a fixed order.
	Results []Result
}

// Side is the execution seam. Run restores its fixtures before it returns. An
// error means that the side is unusable, never that the function failed.
type Side interface {
	// Begin and End prove that the objects are the expected ones and that no
	// fixture row exists or remains.
	Begin(ctx context.Context) error
	Run(ctx context.Context, c Call) (Outcome, error)
	End(ctx context.Context) error
}

// A protected source discloses neither its key nor a raw result in a
// report. Provenance follows the actual runner, independent of CLI flags.
type protectedSource interface {
	Side
	ReadonlyApprovalHash() string
	ObservationMAC(caseHash, side string, ordinal int, value string) string
}
