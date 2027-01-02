//go:build dm8

package cli

import "github.com/whynpc9/dbark/internal/target/dm8"

func init() {
	adapters["dm8"] = targetAdapter{destination: dm8.OpenDestination, recovery: dm8.OpenRecovery, observer: dm8.OpenObserver, verifier: dm8.OpenVerifier, cleaner: dm8.OpenCleaner,
		sandbox: dm8.OpenSandbox, admit: dm8.AdmitSandbox}
}
