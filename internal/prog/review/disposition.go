package review

import "github.com/whynpc9/dbark/internal/artifact"

const DispositionVersion = 1

type Disposition struct {
	FormatVersion int      `json:"format_version"`
	Strategy      string   `json:"strategy"`
	Differences   []string `json:"differences"`
}

// The original scalar workflow has no file. Its sole strategy was translation.
// Other dispositions need different gates, never ignore them here.
func ParseDisposition(data []byte) (Disposition, error) {
	d := Disposition{DispositionVersion, "translate", []string{}}
	if data != nil && (artifact.Decode(data, &d) != nil || d.FormatVersion != DispositionVersion ||
		d.Strategy != "translate" && d.Strategy != "reimplement" || len(d.Differences) != 0) {
		return Disposition{}, artifact.ErrInvalid
	}
	return d, nil
}
