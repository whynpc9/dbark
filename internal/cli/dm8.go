//go:build dm8

package cli

import "github.com/whynpc9/dbark/internal/target/dm8"

func init() {
	openDestination = dm8.OpenDestination
	openVerifier = dm8.OpenVerifier
}
