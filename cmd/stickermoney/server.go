package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// A separate listener means the public webhook router never mounts admin endpoints.
func listener(ctx context.Context, addr string, handler http.Handler, failures chan<- error) (func(), error) {
	if addr == "" {
		return func() {}, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, errors.New("não foi possível abrir listener HTTP")
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case failures <- errors.New("listener HTTP interrompido"):
			case <-ctx.Done():
			}
		}
	}()
	return func() {
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(deadline) != nil {
			_ = srv.Close()
		}
		<-done
	}, nil
}
