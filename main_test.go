package main

import (
	"net"
	"testing"
)

func TestListenLoopbackRejectsNonLoopbackAddresses(t *testing.T) {
	for _, address := range []string{"0.0.0.0:8080", "[::]:8080", "192.0.2.1:8080", "localhost:8080", ":8080"} {
		t.Run(address, func(t *testing.T) {
			listener, err := listenLoopback(address)
			if err == nil {
				listener.Close()
				t.Fatal("expected non-loopback address to be rejected")
			}
		})
	}
}

func TestListenLoopbackAcceptsLiteralLoopbackAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(address, func(t *testing.T) {
			listener, err := listenLoopback(address)
			if err != nil {
				t.Fatalf("listenLoopback() error = %v", err)
			}
			defer listener.Close()
			if !listener.Addr().(*net.TCPAddr).IP.IsLoopback() {
				t.Fatalf("listener bound to non-loopback IP %q", listener.Addr())
			}
		})
	}
}
