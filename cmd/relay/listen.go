package main

import (
	"net"
	"sync"
)

// capListener bounds simultaneous accepted connections so a public sandbox
// cannot be held open by an unbounded number of clients. Close unblocks Accept.
type cappedListener struct {
	net.Listener
	sem  chan struct{}
	done chan struct{}
	once sync.Once
}

func capListener(ln net.Listener, n int) net.Listener {
	if n < 1 {
		n = 1
	}
	return &cappedListener{Listener: ln, sem: make(chan struct{}, n), done: make(chan struct{})}
}

func (l *cappedListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case l.sem <- struct{}{}:
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &cappedConn{Conn: c, sem: l.sem}, nil
}

func (l *cappedListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type cappedConn struct {
	net.Conn
	sem  chan struct{}
	once sync.Once
}

func (c *cappedConn) Close() error {
	c.once.Do(func() { <-c.sem })
	return c.Conn.Close()
}
