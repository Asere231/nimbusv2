package csi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// kubelet calls a node over HTTP/2 as gRPC does.
type kubelet struct {
	t *testing.T
	c *http.Client
}

func newKubelet(t *testing.T, n Node) kubelet {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return kubelet{t, &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Protocols: &p,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			here, there := net.Pipe()
			go n.Serve(ctx, there)
			return here, nil
		}}}}
}

func (k kubelet) call(method string, m message) (fields, string, string) {
	k.t.Helper()
	body := make([]byte, 5)
	binary.BigEndian.PutUint32(body[1:], uint32(len(m)))
	res, err := k.c.Post("http://node/"+method, "application/grpc", bytes.NewReader(append(body, m...)))
	if err != nil {
		k.t.Fatal(method, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var f fields
	if len(raw) >= 5 {
		if int(binary.BigEndian.Uint32(raw[1:])) != len(raw)-5 {
			k.t.Fatal(method, raw)
		}
		if f, err = parse(raw[5:]); err != nil {
			k.t.Fatal(method, err)
		}
	}
	return f, res.Trailer.Get("Grpc-Status"), res.Trailer.Get("Grpc-Message")
}

func TestAKubeletsCalls(t *testing.T) {
	var did []string
	var got Volume
	fail := error(nil)
	keep := func(what string) func(context.Context, Volume) error {
		return func(_ context.Context, v Volume) error { did, got = append(did, what), v; return fail }
	}
	path := func(what string) func(context.Context, string) error {
		return func(_ context.Context, p string) error { did = append(did, what+" "+p); return fail }
	}
	k := newKubelet(t, Node{Driver: "file.csi.azure.com", Version: "v1", ID: "node-1", Endpoint: "/csi.sock",
		Stage: keep("stage"), Publish: keep("publish"), Unstage: path("unstage"), Unpublish: path("unpublish")})

	f, status, _ := k.call("pluginregistration.Registration/GetInfo", nil)
	if status != "0" || f.text(1) != "CSIPlugin" || f.text(2) != "file.csi.azure.com" || f.text(3) != "/csi.sock" || f.text(4) != "1.0.0" {
		t.Error(status, f)
	}
	if f, _, _ := k.call("csi.v1.Node/NodeGetInfo", nil); f.text(1) != "node-1" {
		t.Error(f)
	}
	f, _, _ = k.call("csi.v1.Node/NodeGetCapabilities", nil)
	c, _ := f.message(1)
	rpc, _ := c.message(1)
	if rpc.numbers[1] != 1 {
		t.Error("the kubelet stages a volume only for a driver that says it does", f)
	}

	want := Volume{ID: "v", Staging: "/stage", Secrets: map[string]string{"key": "s=="}, Context: map[string]string{"shareName": "docs", "empty": ""},
		FSType: "cifs", Flags: []string{"dir_mode=0777", "nobrl"}}
	var mount, capability, m message
	mount.text(1, want.FSType)
	for _, f := range want.Flags {
		mount.text(2, f)
	}
	capability.bytes(2, mount)
	m.text(1, "v")
	m.text(3, "/stage")
	stage := append(message(nil), m...)
	stage.bytes(4, capability)
	stage.entries(5, want.Secrets)
	stage.entries(6, want.Context)
	if _, status, said := k.call("csi.v1.Node/NodeStageVolume", stage); status != "0" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s %s %+v", status, said, got)
	}
	m.text(4, "/pod")
	m.bytes(5, capability)
	m.number(6, 1)
	m.entries(7, want.Secrets)
	m.entries(8, want.Context)
	want.Target, want.ReadOnly = "/pod", true
	if _, status, said := k.call("csi.v1.Node/NodePublishVolume", m); status != "0" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s %s %+v", status, said, got)
	}

	fail = errors.New("no share\n100% gone")
	var un message
	un.text(1, "v")
	un.text(2, "/pod")
	if _, status, said := k.call("csi.v1.Node/NodeUnpublishVolume", un); status != "13" || said != "no share%0A100%25 gone" {
		t.Error(status, said)
	}
	if _, status, _ := k.call("csi.v1.Node/NodeUnstageVolume", nil); status != "3" {
		t.Error("a volume without a name", status)
	}
	if _, status, _ := k.call("csi.v1.Node/NodeStageVolume", message{0x0a, 0x7f, 'v'}); status != "3" {
		t.Error("a message cut short", status)
	}
	if _, status, _ := k.call("csi.v1.Controller/CreateVolume", nil); status != "12" {
		t.Error(status)
	}
	if !reflect.DeepEqual(did, []string{"stage", "publish", "unpublish /pod"}) {
		t.Error(did)
	}
}

func FuzzParse(f *testing.F) {
	var m message
	m.text(1, "a")
	m.number(2, 300)
	f.Add([]byte(m))
	f.Add([]byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01})
	f.Fuzz(func(t *testing.T, raw []byte) { _, _ = parse(raw) })
}
