// Package csi is the half of a Container Storage Interface driver that a node
// has: what a kubelet calls to put a volume where a pod wants it. A driver
// listens on two Unix sockets of its node. On one the kubelet asks who it is
// (pluginregistration.Registration), and on the other it sends the work
// (csi.v1.Identity and csi.v1.Node). Both are gRPC, which is HTTP/2 with a
// message and a five-byte prefix as each body, and a status in the trailers.
//
// Message shapes: csi.proto of container-storage-interface/spec v1.x and the
// kubelet's pluginregistration/v1/api.proto.
package csi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Volume is one that a kubelet wants in a place.
type Volume struct {
	ID string
	// Staging is where a node keeps it once, for all of its pods, and Target
	// where one pod has it. One declared inside a pod has no staging place.
	Staging, Target string
	ReadOnly        bool
	Context         map[string]string // the attributes of the volume, and who the pod is
	Secrets         map[string]string
	FSType          string
	Flags           []string // mountOptions
}

// Node is a driver on one node.
type Node struct {
	Driver, Version string
	ID              string // the node's name
	Endpoint        string // the socket that the work is sent to

	Stage     func(context.Context, Volume) error
	Publish   func(context.Context, Volume) error
	Unstage   func(ctx context.Context, path string) error
	Unpublish func(ctx context.Context, path string) error
}

// Error is a refusal with a gRPC code of its own. Any other is Internal, which
// the kubelet tries again as well.
type Error struct {
	Code int
	Text string
}

func (e *Error) Error() string { return e.Text }

const (
	codeInvalid       = 3
	codeUnimplemented = 12
	codeInternal      = 13
)

// Serve answers one connection until the other side closes it.
func (n Node) Serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	ended := make(chan struct{})
	srv := &http.Server{
		Protocols: &p,
		Handler:   n,
		ErrorLog:  log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	l := &oneConn{conn: &watchedConn{Conn: conn, closed: ended}, done: ctx.Done(), ended: ended}
	_ = srv.Serve(l)
	_ = srv.Close()
}

// oneConn is a listener with one connection.
type oneConn struct {
	conn  net.Conn
	given bool
	done  <-chan struct{}
	ended chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	if !l.given {
		l.given = true
		return l.conn, nil
	}
	select {
	case <-l.ended:
	case <-l.done:
	}
	return nil, net.ErrClosed
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// maxMessage is gRPC's own limit for one.
const maxMessage = 4 << 20

func (n Node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
	answer, err := n.call(r)
	if err == nil {
		head := make([]byte, 5, 5+len(answer))
		binary.BigEndian.PutUint32(head[1:], uint32(len(answer)))
		_, _ = w.Write(append(head, answer...))
	} else {
		w.WriteHeader(http.StatusOK)
	}
	code := 0
	if err != nil {
		code = codeInternal
		var said *Error
		if errors.As(err, &said) {
			code = said.Code
		}
		w.Header().Set("Grpc-Message", escape(err.Error()))
	}
	w.Header().Set("Grpc-Status", strconv.Itoa(code))
}

// escape is how gRPC puts text in a trailer.
func escape(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if c := s[i]; c < ' ' || c > '~' || c == '%' {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (n Node) call(r *http.Request) (message, error) {
	head := make([]byte, 5)
	if _, err := io.ReadFull(r.Body, head); err != nil {
		return nil, &Error{codeInvalid, "the call has no message"}
	}
	size := binary.BigEndian.Uint32(head[1:])
	if head[0] != 0 || size > maxMessage {
		return nil, &Error{codeUnimplemented, "the message is compressed or too large"}
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(r.Body, raw); err != nil {
		return nil, &Error{codeInvalid, "the message is cut short"}
	}
	f, err := parse(raw)
	if err != nil {
		return nil, &Error{codeInvalid, err.Error()}
	}

	var out message
	switch r.URL.Path {
	case "/pluginregistration.Registration/GetInfo":
		out.text(1, "CSIPlugin")
		out.text(2, n.Driver)
		out.text(3, n.Endpoint)
		out.text(4, "1.0.0")
	case "/pluginregistration.Registration/NotifyRegistrationStatus":
		if f.numbers[1] == 0 {
			log.Printf("the kubelet of %s did not take the volume driver %s: %s", n.ID, n.Driver, f.text(2))
		}
	case "/csi.v1.Identity/GetPluginInfo":
		out.text(1, n.Driver)
		out.text(2, n.Version)
	case "/csi.v1.Identity/GetPluginCapabilities":
	case "/csi.v1.Identity/Probe":
		var ready message
		ready.number(1, 1)
		out.bytes(1, ready)
	case "/csi.v1.Node/NodeGetInfo":
		out.text(1, n.ID)
	case "/csi.v1.Node/NodeGetCapabilities":
		var kind, rpc message
		kind.number(1, 1) // STAGE_UNSTAGE_VOLUME
		rpc.bytes(1, kind)
		out.bytes(1, rpc)
	case "/csi.v1.Node/NodeStageVolume":
		v, err := volumeOf(f, 0, 3, 4, 0, 5, 6)
		if err != nil {
			return nil, err
		}
		if v.Staging == "" {
			return nil, &Error{codeInvalid, "the volume has no staging path"}
		}
		return nil, n.Stage(r.Context(), v)
	case "/csi.v1.Node/NodePublishVolume":
		v, err := volumeOf(f, 4, 3, 5, 6, 7, 8)
		if err != nil {
			return nil, err
		}
		if v.Target == "" {
			return nil, &Error{codeInvalid, "the volume has no target path"}
		}
		return nil, n.Publish(r.Context(), v)
	case "/csi.v1.Node/NodeUnstageVolume", "/csi.v1.Node/NodeUnpublishVolume":
		if f.text(1) == "" || f.text(2) == "" {
			return nil, &Error{codeInvalid, "the volume or its path is not given"}
		}
		if strings.HasSuffix(r.URL.Path, "/NodeUnstageVolume") {
			return nil, n.Unstage(r.Context(), f.text(2))
		}
		return nil, n.Unpublish(r.Context(), f.text(2))
	default:
		return nil, &Error{codeUnimplemented, "Nimbus does not serve " + r.URL.Path}
	}
	return out, nil
}

// volumeOf reads a volume, whose parts have other numbers in each call.
func volumeOf(f fields, target, staging, capability, readOnly, secrets, attributes int) (Volume, error) {
	v := Volume{ID: f.text(1), Staging: f.text(staging), Secrets: f.entries(secrets), Context: f.entries(attributes)}
	if target > 0 {
		v.Target = f.text(target)
	}
	if readOnly > 0 {
		v.ReadOnly = f.numbers[readOnly] != 0
	}
	c, ok := f.message(capability)
	if v.ID == "" || !ok {
		return v, &Error{codeInvalid, "the volume or how it is to be mounted is not given"}
	}
	if _, block := c.message(1); block {
		return v, &Error{codeInvalid, "a file share is not a block device"}
	}
	if m, ok := c.message(2); ok {
		v.FSType, v.Flags = m.text(1), m.texts(2)
	}
	return v, nil
}
