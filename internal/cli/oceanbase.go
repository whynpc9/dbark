//go:build oceanbase

package cli

import "github.com/whynpc9/dbark/internal/target/oceanbase"

func init() {
	adapters["oceanbase_mysql"] = targetAdapter{destination: oceanbase.OpenDestination, recovery: oceanbase.OpenRecovery, observer: oceanbase.OpenObserver, verifier: oceanbase.OpenVerifier}
}
