// Package listenerlimit provides an optional cap on accepted TCP connections.
package listenerlimit

import (
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
)

// Parse reads MAX_CONNECTIONS. A missing, blank, or zero value disables the cap.
func Parse(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(value, 10, strconv.IntSize-1)
	if err != nil {
		return 0, errors.New("MAX_CONNECTIONS must be a non-negative decimal integer")
	}
	return int(n), nil
}

// Wrap limits the number of connections that have been accepted but not yet
// closed. At capacity, Accept waits, leaving new connections in the OS backlog.
// A non-positive limit returns the original listener unchanged.
func Wrap(listener net.Listener, maxConnections int) net.Listener {
	if maxConnections <= 0 {
		return listener
	}
	return &limitedListener{
		Listener: listener,
		permits:  make(chan struct{}, maxConnections),
		done:     make(chan struct{}),
	}
}

type limitedListener struct {
	net.Listener
	permits   chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.permits <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}

	// The slot and done may become ready together. Prefer shutdown rather
	// than calling the underlying listener after we have been closed.
	select {
	case <-l.done:
		<-l.permits
		return nil, net.ErrClosed
	default:
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.permits
		return nil, err
	}
	select {
	case <-l.done:
		_ = conn.Close()
		<-l.permits
		return nil, net.ErrClosed
	default:
		return &limitedConn{Conn: conn, permits: l.permits}, nil
	}
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.done) // Wake Accept calls blocked on capacity as well as on I/O.
		l.closeErr = l.Listener.Close()
	})
	return l.closeErr
}

type limitedConn struct {
	net.Conn
	permits   chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func (c *limitedConn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.Conn.Close()
		<-c.permits
	})
	return c.closeErr
}

// Preserve the TCP capabilities used by net/http for streaming and its
// graceful half-close, even though it sees our wrapper rather than a TCPConn.
func (c *limitedConn) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(c.Conn, src)
}

func (c *limitedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.ErrUnsupported
}
