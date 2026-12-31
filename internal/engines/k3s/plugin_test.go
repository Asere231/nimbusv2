package k3s

import (
	"context"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/csi"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// The kubelet's gRPC is Go's, and so is the client that a node's ctr has. It
// asks for containerd, which a driver is not: the answer to that has come all
// the way from here. The second start stands for a Nimbus that was killed.
func TestARealNodeReachesADriver(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run against a real daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d := &docker.CLI{}
	if err := d.Available(ctx); err != nil {
		t.Skip(err)
	}
	e := New(Config{NamePrefix: "nimbus-plugintest"}, d, nil, "test")
	const name = "nimbus-plugintest-node"
	_ = d.Remove(ctx, name)
	t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
	if _, err := d.Run(ctx, docker.RunOptions{Name: name, Image: Config{}.withDefaults().Image, Entrypoint: "sleep", Args: []string{"600"}}); err != nil {
		t.Fatal(err)
	}
	node := csi.Node{Driver: "test.csi", ID: "n"}
	for range 2 {
		var served atomic.Int32
		ctx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- e.ServePlugin(ctx, name, "test.csi", func(ctx context.Context, c net.Conn) { served.Add(1); node.Serve(ctx, c) })
		}()
		var said string
		for range 20 {
			out, err := d.Exec(ctx, name, "sh", "-c", "ctr --connect-timeout 5s --timeout 6s -a "+PluginEndpoint("test.csi")+" version 2>&1; ls "+kubeletDir+"/plugins_registry | wc -l")
			if said = string(out); err == nil && strings.Contains(said, "Nimbus does not serve") {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !strings.Contains(said, "Nimbus does not serve") || served.Load() == 0 || !strings.HasSuffix(strings.TrimSpace(said), "\n1") {
			t.Error(said)
		}
		stop()
		<-done
	}
	if err := e.StopPlugin(ctx, name, "test.csi"); err != nil {
		t.Fatal(err)
	}
	if out, _ := d.Exec(ctx, name, "sh", "-c", "ps | grep -c [n]imbus-plugin; ls "+kubeletDir+"/plugins_registry | wc -l"); strings.TrimSpace(string(out)) != "0\n0" {
		t.Errorf("left on the node: %s", out)
	}
}
