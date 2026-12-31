// Package dbtls configures certificate verification for database endpoints.
package dbtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"os"
)

// Client requires TLS 1.2 and a matching peer identity. An explicit trust
// bundle replaces the system roots.
func Client(host, caFile string) (*tls.Config, error) {
	tc := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if caFile != "" {
		f, err := os.Open(caFile)
		if err != nil {
			return nil, errors.New("cannot open trust root")
		}
		defer f.Close()
		const maxTrustBundle = 1 << 20
		root, err := io.ReadAll(io.LimitReader(f, maxTrustBundle+1))
		tc.RootCAs = x509.NewCertPool()
		if err != nil || len(root) > maxTrustBundle || !tc.RootCAs.AppendCertsFromPEM(root) {
			return nil, errors.New("cannot load trust root")
		}
	}
	return tc, nil
}
