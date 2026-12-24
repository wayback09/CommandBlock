// Package netx holds the HTTP plumbing shared by everything that talks to the internet.
package netx

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

var shared = NewTransport(10*time.Second, 5*time.Second)

// Client returns a client on the shared transport. A zero timeout means the
// request is bounded only by its context and the transport's health checks.
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: logged{shared}, Timeout: timeout}
}

// NewTransport returns a transport that notices dead connections. Without the
// HTTP/2 health check, a connection that silently stalls stays in the pool and
// every later request hangs on it until its context expires.
func NewTransport(pingAfter, pingTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 3 * time.Minute, // large free or local models can be slow to start
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          10,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout:  pingAfter,
			PingTimeout:      pingTimeout,
			WriteByteTimeout: pingAfter,
		},
	}
}

// IsTransient reports whether err is a network failure worth retrying, as
// opposed to an answer from the server or a cancellation.
func IsTransient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var oe *net.OpError
	return errors.As(err, &oe) || strings.Contains(err.Error(), "http2: ")
}

// Offline reports whether err means this computer has no working internet right
// now, rather than that one server refused or does not exist.
func Offline(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return !dns.IsNotFound && (dns.IsTimeout || dns.IsTemporary)
	}
	return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETDOWN)
}

// offlineWait is how long Get waits for the internet to come back.
var offlineWait = time.Minute

// Wait sleeps for d, or returns early with the context's error.
func Wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Get sends a body-less request, retrying dropped connections and overloaded servers.
func Get(client *http.Client, req *http.Request) (*http.Response, error) {
	const attempts = 3
	start := time.Now()
	for i := 1; ; i++ {
		resp, err := client.Do(req.Clone(req.Context()))
		busy := err == nil && (resp.StatusCode == 429 || resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504)
		if (i >= attempts && !(Offline(err) && time.Since(start) < offlineWait)) || req.Context().Err() != nil || (!busy && !IsTransient(err)) {
			return resp, err
		}
		if busy {
			resp.Body.Close()
		}
		if Offline(err) && time.Since(start) < offlineWait {
			i = 1 // being offline says nothing about this request
		}
		if werr := Wait(req.Context(), time.Duration(i)*time.Second); werr != nil {
			return nil, werr
		}
	}
}
