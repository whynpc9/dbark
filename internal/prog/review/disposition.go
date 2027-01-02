package review

import "github.com/whynpc9/dbark/internal/prog/disposition"

const DispositionVersion = disposition.FormatVersion

type Disposition = disposition.Plan

// ParseDisposition is the scalar convenience entry point. Object reviews
// pass their triage risks to disposition.Parse to check manual strategies.
func ParseDisposition(data []byte) (Disposition, error) {
	return disposition.Parse(data, nil)
}
