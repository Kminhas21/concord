package test

import (
	"io"
	"net"
	"sync"
	"testing"
)

// StartProxy forwards TCP connections to target until the test ends and returns
// its address. onSend is called with each chunk a client sends, before it is
// forwarded, so a test can act at an exact point between two client commands.
func StartProxy(t *testing.T, target string, onSend func(chunk []byte)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go proxyConn(client, target, onSend)
		}
	}()
	return ln.Addr().String()
}

func proxyConn(client net.Conn, target string, onSend func([]byte)) {
	upstream, err := net.Dial("tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	var once sync.Once
	closeBoth := func() { once.Do(func() { _ = client.Close(); _ = upstream.Close() }) }
	go func() {
		defer closeBoth()
		_, _ = io.Copy(client, upstream)
	}()
	defer closeBoth()
	buf := make([]byte, 64*1024)
	for {
		n, err := client.Read(buf)
		if n > 0 {
			onSend(buf[:n])
			if _, err := upstream.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
