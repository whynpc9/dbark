package cli

// Command exit codes are part of the public protocol (PRD section 12.4).
const (
	OK           = 0
	Usage        = 2
	Blocked      = 3
	Recoverable  = 4
	Unknown      = 5
	VerifyFailed = 6
	Unsafe       = 7
	Interrupted  = 130
)
