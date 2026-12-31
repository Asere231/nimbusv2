package aws

import (
	"context"
	"net/http"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/k3s"
)

// Deletes with Docker down: see internal/engines/docker/leftovers.go.

func dockerIsBack(t *testing.T, s *Server, f *docker.Fake) {
	t.Helper()
	f.SetUnavailable(false)
	if err := s.k3s.Docker().Available(context.Background()); err != nil {
		t.Fatal(err)
	}
	if owed := s.leftovers.Owed(); len(owed) != 0 {
		t.Errorf("still owed %+v", owed)
	}
}

func TestAFunctionDeletedWithDockerDown(t *testing.T) {
	s, f := newLambdaTestServer(t)
	seedLambda(t, s, f)
	there := len(f.Containers())
	f.SetUnavailable(true)
	lambdaCall(t, s, "DELETE", "/2015-03-31/functions/gone", "")
	if s.store.Exists(delFn) || there == 0 || len(f.Containers()) != there {
		t.Fatalf("exists %v, containers %v", s.store.Exists(delFn), f.Containers())
	}
	dockerIsBack(t, s, f)
	lambdaGone(t, "Docker is back", s, f, delFn, delFn+":1")
}

func TestAClusterDeletedWithDockerDown(t *testing.T) {
	s, f := seedEKS(t, "ACTIVE")
	f.SetUnavailable(true)
	restJSON(t, s, http.MethodDelete, "/clusters/c", "")
	eventually(t, "the cluster is gone", func() bool { return eksStatus(s) == "404" })
	if len(f.Containers()) != 2 {
		t.Fatalf("containers %v", f.Containers())
	}
	dockerIsBack(t, s, f)
	if left := f.Containers(); len(left) != 0 {
		t.Errorf("containers left: %v", left)
	}
}

func TestAnInstanceTerminatedWithDockerDown(t *testing.T) {
	s := newEKSTestServer(t)
	f := docker.NewFakeFor(t)
	f.Images["debian:12"] = true
	s.UseDocker(f)
	id := runWithProfile(t, s, "", "")
	eventually(t, "it runs", func() bool { return len(f.Containers()) == 1 && s.vms.Get(id) != nil })
	f.SetUnavailable(true)
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
	eventually(t, "it is terminated", func() bool { return len(s.leftovers.Owed()) != 0 && s.vms.Get(id) == nil })
	if len(f.Containers()) != 1 {
		t.Fatalf("containers %v", f.Containers())
	}
	dockerIsBack(t, s, f)
	if left := f.Containers(); len(left) != 0 {
		t.Errorf("containers left: %v", left)
	}
}

// The cluster stays, so it is changed and not removed: a node group's nodes, and
// an add-on's software.
func TestPartsOfAClusterDeletedWithDockerDown(t *testing.T) {
	s, f := seedEKS(t, "ACTIVE")
	seedNodegroup(t, s, "staying", "ACTIVE")
	seedNodegroup(t, s, "going", "ACTIVE")
	s.k3s.Put(&k3s.Cluster{ResourceID: s.eksClusterARN("c"), Name: "c", Container: "x-server", Agents: []string{"x-agent-1"}})
	_ = f.Stop(context.Background(), "x-agent-1") // so there is no drain to wait for
	_ = f.Stop(context.Background(), "x-server")
	f.SetUnavailable(true)
	restJSON(t, s, http.MethodDelete, "/clusters/c/node-groups/going", "")
	eventually(t, "the group is gone", func() bool { return nodegroupStatus(s, "going") == "404" })
	s.finishAddonDelete("c", "arn:addon", "coredns", false)
	if len(f.Containers()) != 2 || len(s.leftovers.Owed()) != 2 {
		t.Fatalf("containers %v, owed %+v", f.Containers(), s.leftovers.Owed())
	}
	done := map[string]bool{}
	f.SetUnavailable(false)
	for _, d := range s.leftovers.Owed() {
		// Its server is stopped, so the nodes go and the cluster cannot say so yet.
		if err := s.redoInCluster(context.Background(), d.Name, d.What); err == nil && d.What == "nodes" {
			t.Error("done with a cluster that does not answer")
		}
		done[d.What] = true
	}
	if !done["nodes"] || !done["addon coredns"] {
		t.Errorf("done: %v", done)
	}
	if left := f.Containers(); len(left) != 1 || left[0].Name != "x-server" {
		t.Errorf("containers left: %v, want the server alone", left)
	}
	s.k3s.Remove(s.eksClusterARN("c"))
	for _, what := range []string{"nodes", "addon coredns"} {
		if s.redoInCluster(context.Background(), s.eksClusterARN("c"), what) == nil {
			t.Errorf("%s: done with a cluster that is not running", what)
		}
	}
	if err := s.redoInCluster(context.Background(), "arn:no-such-cluster", "nodes"); err != nil {
		t.Errorf("a cluster that has gone: %v", err)
	}
}
