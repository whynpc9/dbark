package testkit

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// New keys per disposable instance. Only the public trust root is given to the
// client. No certificate, private key or password is checked into the repo.
func fixtureTLS(t testing.TB) (caFile string, env []string) {
	t.Helper()
	key := func() *rsa.PrivateKey {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, serverKey := key(), key()
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dbark test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "dbark-fixture"},
		// Trust the loopback IP but omit localhost to exercise name checks.
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{"dbark-fixture"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert := func(template *x509.Certificate, k *rsa.PrivateKey) []byte {
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	caFile = filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(caFile, cert(ca, caKey), 0600); err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(serverKey)})
	return caFile, []string{"DBARK_CERT=" + string(cert(server, serverKey)), "DBARK_KEY=" + string(keyPEM)}
}

const installCertificate = `
set -eu
umask 077
printf '%s' "$DBARK_CERT" > /tmp/server.pem
printf '%s' "$DBARK_KEY" > /tmp/server.key
unset DBARK_CERT DBARK_KEY
umask 022
`

const startPostgres = installCertificate + `
chown postgres /tmp/server.pem /tmp/server.key
exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tmp/server.pem -c ssl_key_file=/tmp/server.key
`

const startSQLServer = installCertificate + `
printf '%s\n' '[network]' 'tlscert = /tmp/server.pem' 'tlskey = /tmp/server.key' 'forceencryption = 1' > /var/opt/mssql/mssql.conf
exec /opt/mssql/bin/sqlservr
`
