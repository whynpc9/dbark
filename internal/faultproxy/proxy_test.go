package faultproxy_test

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
)

func TestRealResponseLoss(t *testing.T) {
	for _, reply := range []bool{true, false} {
		name := "upstream EOF"
		if reply {
			name = "commit response"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			p, err := faultproxy.Start(ctx, ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			client, err := net.DialTimeout("tcp", p.Address(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			deadline, _ := ctx.Deadline()
			ln.(*net.TCPListener).SetDeadline(deadline)
			server, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			server.SetDeadline(deadline)
			client.SetDeadline(deadline)
			send := func(from, to net.Conn, value string) {
				t.Helper()
				if _, err := io.WriteString(from, value); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, len(value))
				if _, err := io.ReadFull(to, buf); err != nil || string(buf) != value {
					t.Fatal("relay changed data", err)
				}
			}
			send(client, server, "write")
			send(server, client, "ok")
			if p.Arm() != nil || p.Arm() == nil {
				t.Fatal("expected one-shot fault")
			}
			send(client, server, "commit")
			if reply {
				if _, err := io.WriteString(server, "committed"); err != nil {
					t.Fatal(err)
				}
			}
			server.Close()
			if n, err := client.Read(make([]byte, 32)); n != 0 || err == nil || ctx.Err() != nil || p.Dropped() != reply {
				t.Fatalf("client read %d, err=%v, dropped=%v", n, err, p.Dropped())
			}
		})
	}
}

func TestCloseBeforeConnection(t *testing.T) {
	p, err := faultproxy.Start(t.Context(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if p.Dropped() {
		t.Fatal("recorded a nonexistent reply")
	}
}
