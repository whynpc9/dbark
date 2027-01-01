// Package faultproxy provides a one-connection TCP relay for live contract
// tests. It never parses, persists, or logs database traffic.
package faultproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"
)

const (
	idle = iota
	setup
	setupSent
	armed
	delaying
	held
	sent
	dropped
)

type Proxy struct {
	addr   string
	state  atomic.Int32
	cancel context.CancelFunc
	done   chan struct{}
	paused chan struct{}
	resume chan struct{}
}

// Start listens only on loopback. After accepting the test client it closes
// the listener, so a transparent reconnect cannot hide a failed operation.
func Start(ctx context.Context, upstream string) (*Proxy, error) {
	return start(ctx, upstream, false)
}

// StartWithReset drops the selected response with a TCP reset instead of EOF.
func StartWithReset(ctx context.Context, upstream string) (*Proxy, error) {
	return start(ctx, upstream, true)
}

func start(ctx context.Context, upstream string, reset bool) (*Proxy, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &Proxy{addr: listener.Addr().String(), cancel: cancel, done: make(chan struct{}),
		paused: make(chan struct{}), resume: make(chan struct{})}
	go p.serve(ctx, listener, upstream, reset)
	return p, nil
}

func (p *Proxy) Address() string { return p.addr }

// Arm must be called on a quiescent session after the preceding response
// was consumed, immediately before the operation whose reply must be lost.
func (p *Proxy) Arm() error {
	if !p.state.CompareAndSwap(idle, armed) {
		return errors.New("fault already armed")
	}
	return nil
}

// ArmAfterSetup lets one synchronous setup exchange through, then drops
// the next operation's reply. The DM8 driver allocates a statement handle
// before sending the DDL. Tests independently confirm its effect by ID.
func (p *Proxy) ArmAfterSetup() error {
	if !p.state.CompareAndSwap(idle, setup) {
		return errors.New("fault already armed")
	}
	return nil
}

// Delay disconnects the client on its next request, keeping that request
// in flight and the server transaction open until Release. The returned
// channel closes only once the request has reached the relay.
func (p *Proxy) Delay() (<-chan struct{}, error) {
	if !p.state.CompareAndSwap(idle, delaying) {
		return nil, errors.New("fault already armed")
	}
	return p.paused, nil
}

func (p *Proxy) Release() error {
	if !p.state.CompareAndSwap(held, sent) {
		return errors.New("no request held")
	}
	close(p.resume)
	return nil
}

// Dropped is true only after receiving nonempty server traffic following
// the armed request. An upstream dial error or early EOF cannot satisfy it.
func (p *Proxy) Dropped() bool { return p.state.Load() == dropped }

func (p *Proxy) Close() {
	p.cancel()
	<-p.done
}

func (p *Proxy) serve(ctx context.Context, listener net.Listener, upstream string, reset bool) {
	defer close(p.done)
	defer p.cancel()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	client, err := listener.Accept()
	stop()
	listener.Close()
	if err != nil {
		return
	}
	defer client.Close()
	if reset && client.(*net.TCPConn).SetLinger(0) != nil {
		return
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	server, err := dialer.DialContext(ctx, "tcp", upstream)
	if err != nil {
		return
	}
	defer server.Close()
	closePair := func() { client.Close(); server.Close() }
	stop = context.AfterFunc(ctx, closePair)
	defer stop()
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		defer closePair()
		_, _ = io.Copy(writer(func(b []byte) (int, error) {
			if p.state.CompareAndSwap(delaying, held) {
				client.Close()
				close(p.paused)
				select {
				case <-p.resume:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
				n, err := server.Write(b)
				if err == nil {
					// Do not let client EOF close the upstream socket
					// until the server's reply has been observed.
					<-ctx.Done()
				}
				return n, err
			}
			if !p.state.CompareAndSwap(setup, setupSent) {
				p.state.CompareAndSwap(armed, sent)
			}
			return server.Write(b)
		}), client)
	}()
	_, _ = io.Copy(writer(func(b []byte) (int, error) {
		if len(b) > 0 && p.state.CompareAndSwap(sent, dropped) {
			return 0, io.ErrClosedPipe
		}
		if len(b) > 0 {
			p.state.CompareAndSwap(setupSent, armed)
		}
		return client.Write(b)
	}), server)
	closePair()
	p.cancel()
	<-requestDone
}

type writer func([]byte) (int, error)

func (w writer) Write(b []byte) (int, error) { return w(b) }
