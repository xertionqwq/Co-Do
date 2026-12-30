// Package testserver 为 HTTP 和 WebSocket 测试提供本机监听器。
package testserver

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// New 在禁止 TCP 监听的测试环境使用内存连接，仍走完整 HTTP 协议。
func New(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		ln = &pipeListener{incoming: make(chan net.Conn), done: make(chan struct{})}
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
	srv.Start()
	if p, ok := ln.(*pipeListener); ok {
		srv.Client().Transport.(*http.Transport).DialContext = p.dial
	}
	return srv
}

type pipeListener struct {
	incoming chan net.Conn
	done     chan struct{}
	once     sync.Once
}

func (p *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }
func (p *pipeListener) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-p.incoming:
		return conn, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	a, b := net.Pipe()
	select {
	case p.incoming <- a:
		return b, nil
	case <-ctx.Done():
	case <-p.done:
	}
	a.Close()
	b.Close()
	return nil, net.ErrClosed
}
