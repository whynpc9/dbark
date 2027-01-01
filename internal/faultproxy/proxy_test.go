package faultproxy_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
)

func TestRealResponseLoss(t *testing.T) {
	for _, name := range []string{"upstream EOF", "commit response", "after setup", "reset"} {
		reply := name != "upstream EOF"
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			start := faultproxy.Start
			if name == "reset" {
				start = faultproxy.StartWithReset
			}
			p, err := start(ctx, ln.Addr().String())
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
			if name == "after setup" {
				if p.ArmAfterSetup() != nil || p.ArmAfterSetup() == nil || p.Arm() == nil {
					t.Fatal("expected one-shot fault after setup")
				}
				send(client, server, "open")
				send(server, client, "handle")
			} else if p.Arm() != nil || p.Arm() == nil {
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
			} else if name == "reset" && errors.Is(err, io.EOF) {
				t.Fatal("expected reset, got EOF")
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

func TestDelayRetainsServerUntilReleaseOrClose(t *testing.T) {
	for _, release := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		deadline, _ := ctx.Deadline()
		ln.(*net.TCPListener).SetDeadline(deadline)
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
		server, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		server.SetDeadline(deadline)
		client.SetDeadline(deadline)
		held, err := p.Delay()
		if err != nil || p.Arm() == nil || p.Release() == nil {
			t.Fatal("wrong initial state")
		}
		if _, err := io.WriteString(client, "commit"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-held:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		buf := make([]byte, 6)
		if n, err := client.Read(buf); n != 0 || err == nil || p.Dropped() {
			t.Fatal("client remained connected or request already completed")
		}
		server.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		if n, err := server.Read(buf); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("request not delayed or server disconnected")
		}
		server.SetDeadline(deadline)
		if !release {
			p.Close()
			if n, err := server.Read(buf); n != 0 || err == nil || p.Dropped() {
				t.Fatal("cancelled request reached the upstream")
			}
			continue
		}
		if p.Release() != nil || p.Release() == nil {
			t.Fatal("expected one-shot release")
		}
		if _, err := io.ReadFull(server, buf); err != nil || string(buf) != "commit" {
			t.Fatal("changed or missing request")
		}
		if _, err := io.WriteString(server, "ok"); err != nil {
			t.Fatal(err)
		}
		if n, err := server.Read(buf); n != 0 || err == nil || ctx.Err() != nil || !p.Dropped() {
			t.Fatal("missing server response")
		}
	}
}
