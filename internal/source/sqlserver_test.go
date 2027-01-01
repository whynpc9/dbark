package source

import (
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
)

func TestHandshakeCauseBelongsToOneLogin(t *testing.T) {
	for _, cause := range []error{io.EOF, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}} {
		d := new(loginDialer)
		socket := loginSocket{dialer: d}
		socket.record(0, cause)
		flat := fmt.Errorf("TLS Handshake failed: cannot read handshake packet: %v", cause)
		got := d.restore(flat)
		if !errors.Is(got, cause) || got.Error() != flat.Error() {
			t.Fatalf("lost handshake cause %v", cause)
		}
		if new(loginDialer).restore(flat) != flat {
			t.Fatal("another connection inherited the failure")
		}
		for _, other := range []error{nil, fmt.Errorf("login failed: %v", cause), errors.New("TLS Handshake failed: tls: failed to verify certificate: x509: unknown authority")} {
			if d.restore(other) != other {
				t.Fatal("unrelated login result changed", other)
			}
		}
	}
}
