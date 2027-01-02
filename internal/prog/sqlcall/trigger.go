package sqlcall

import "github.com/whynpc9/dbark/internal/catalog"

// DMLValue casts a bound value to the planned column type, including
// text. Unlike a routine parameter, a predicate has no typed variable
// to perform that conversion before it is compared.
func DMLValue(c catalog.Column, parameter string) (string, error) {
	typ, err := declare(c)
	if err != nil {
		return "", err
	}
	return "CONVERT(" + typ + "," + parameter + ")", nil
}
