package test

import (
	"io"
	"net"
	"sync"
	"testing"
)

// Proxy is a TCP proxy that lets a test act between two client commands or make
// a dependency unresponsive.
type Proxy struct {
	Addr string

	target string
	onSend func(chunk []byte)
	// Accepted receives a value for each connection accepted after Silence.
	Accepted chan struct{}

	mu     sync.Mutex
	silent bool
	conns  []net.Conn
}

// StartProxy forwards TCP connections to target until the test ends. onSend (may
// be nil) is called with each chunk a client sends, before it is forwarded.
func StartProxy(t *testing.T, target string, onSend func(chunk []byte)) *Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &Proxy{Addr: ln.Addr().String(), target: target, onSend: onSend, Accepted: make(chan struct{}, 64)}
	t.Cleanup(func() { _ = ln.Close(); p.closeConns() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			p.serve(client)
		}
	}()
	return p
}

// Silence drops every connection. New ones are accepted but never answered, like
// a hung server.
func (p *Proxy) Silence() {
	p.mu.Lock()
	p.silent = true
	p.mu.Unlock()
	p.closeConns()
}

func (p *Proxy) closeConns() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

func (p *Proxy) serve(client net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conns = append(p.conns, client)
	if p.silent {
		p.Accepted <- struct{}{}
		return
	}
	upstream, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	p.conns = append(p.conns, upstream)
	go func() {
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}()
	go func() {
		defer func() { _ = upstream.Close() }()
		buf := make([]byte, 64*1024)
		for {
			n, err := client.Read(buf)
			if n > 0 {
				if p.onSend != nil {
					p.onSend(buf[:n])
				}
				if _, err := upstream.Write(buf[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
}
