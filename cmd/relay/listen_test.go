package main

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestCappedListener(t *testing.T) {
	raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := capListener(raw, 1)
	defer func() { _ = ln.Close() }()
	dial := func() net.Conn {
		t.Helper()
		c, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	_ = dial()
	first, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	_ = dial()
	accepted := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); accepted <- c }()
	select {
	case c := <-accepted:
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("accepted beyond connection cap")
	case <-time.After(30 * time.Millisecond):
	}
	_ = first.Close()
	_ = first.Close() // must release exactly once
	var second net.Conn
	select {
	case second = <-accepted:
		if second == nil {
			t.Fatal("accept failed")
		}
	case <-time.After(time.Second):
		t.Fatal("close did not release capacity")
	}
	defer func() { _ = second.Close() }()
	done := make(chan error, 1)
	go func() { _, err := ln.Accept(); done <- err }()
	_ = ln.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("listener close did not unblock accept")
	}
}
