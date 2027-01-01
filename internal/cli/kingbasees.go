//go:build kingbasees

package cli

import "github.com/whynpc9/dbark/internal/target/kingbase"

func init() {
	adapters["kingbasees"] = targetAdapter{destination: kingbase.OpenDestination, recovery: kingbase.OpenRecovery, observer: kingbase.OpenObserver, verifier: kingbase.OpenVerifier}
}
