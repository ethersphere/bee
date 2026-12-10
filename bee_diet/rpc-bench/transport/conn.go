// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport

import (
	"net"
	"os"
	"sync"
	"time"
)

// endpoint is a net.Addr for connections that are not sockets.
type endpoint struct {
	net string
	str string
}

func (e endpoint) Network() string { return e.net }
func (e endpoint) String() string  { return e.str }

// duplexConn is a full-duplex stream made of two pipes.
// Deadlines are no-ops. The frame benchmark does not arm them.
// gRPC calls SetDeadline and treats a nil error as success, so a deadline
// does not interrupt a blocked pipe or shared-memory read.
type duplexConn struct {
	r, w  *os.File
	local net.Addr
	once  sync.Once
}

func newDuplex(r, w *os.File, local net.Addr) *duplexConn {
	return &duplexConn{r: r, w: w, local: local}
}

func (c *duplexConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *duplexConn) Write(p []byte) (int, error) { return c.w.Write(p) }

func (c *duplexConn) Close() error {
	c.once.Do(func() {
		_ = c.r.Close()
		_ = c.w.Close()
	})
	return nil
}

func (c *duplexConn) LocalAddr() net.Addr              { return c.local }
func (c *duplexConn) RemoteAddr() net.Addr             { return c.local }
func (c *duplexConn) SetDeadline(time.Time) error      { return nil }
func (c *duplexConn) SetReadDeadline(time.Time) error  { return nil }
func (c *duplexConn) SetWriteDeadline(time.Time) error { return nil }

// preloadListener yields a fixed list of connections, then blocks until Close.
type preloadListener struct {
	ch   chan net.Conn
	addr net.Addr
	once sync.Once
}

func newPreload(conns []net.Conn, addr net.Addr) *preloadListener {
	ch := make(chan net.Conn, len(conns))
	for _, c := range conns {
		ch <- c
	}
	return &preloadListener{ch: ch, addr: addr}
}

func (l *preloadListener) Accept() (net.Conn, error) {
	c, ok := <-l.ch
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}

func (l *preloadListener) Close() error {
	l.once.Do(func() { close(l.ch) })
	return nil
}

func (l *preloadListener) Addr() net.Addr { return l.addr }
