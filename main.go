package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/clagon/ordior/internal/site"
)

func main() {
	address := flag.String("listen", "127.0.0.1:8080", "literal loopback address to listen on")
	flag.Parse()

	listener, err := listenLoopback(*address)
	if err != nil {
		log.Fatalf("listen rejected: %v", err)
	}
	defer listener.Close()

	fmt.Printf("listening on http://%s\n", listener.Addr())
	server := &http.Server{
		Handler:           site.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server stopped: %v", err)
	}
}

func listenLoopback(address string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid listen address")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("listen address must use a literal loopback IP")
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 0 || number > 65535 {
		return nil, fmt.Errorf("invalid listen port")
	}
	return net.Listen("tcp", net.JoinHostPort(ip.String(), port))
}
