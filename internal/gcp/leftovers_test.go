package gcp

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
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
	owed := slices.DeleteFunc(s.leftovers.Owed(), func(d docker.Debt) bool { return docker.IsDiskRedo(d.What) }) // which only the poll does
	if len(owed) != 0 {
		t.Errorf("still owed %+v", owed)
	}
}

func TestAGCPDeleteWithDockerDown(t *testing.T) {
	for i := range 3 {
		f := docker.NewFakeFor(t)
		s := shutdownServer(t, true, f)
		d := gcpDeletables(s)[i]
		d.seed(t, s, f)
		if d.typ == TypeRunService { // one that has no record, from an older Nimbus
			if _, err := f.Run(context.Background(), docker.RunOptions{Name: "stray", Image: "x", Labels: map[string]string{
				docker.LabelResource: d.id + "/revisions/r0", docker.LabelRole: "service"}}); err != nil {
				t.Fatal(err)
			}
		}
		there := len(f.Containers())
		f.SetUnavailable(true)
		must(t, s, http.MethodDelete, d.path, "")
		if !waitFor(func() bool { return !s.store.Exists(d.id) }) || len(f.Containers()) != there {
			t.Fatalf("%s: with Docker down: exists %v, containers %v", d.typ, s.store.Exists(d.id), f.Containers())
		}
		dockerIsBack(t, s, f)
		d.gone(t, s, f)
	}
}

func TestAGKEClusterAndAJobDeletedWithDockerDown(t *testing.T) {
	s := newGKETestServer(t)
	f := docker.NewFakeFor(t)
	s.UseDocker(f)
	id := s.clusterLink("us-central1-a", "c")
	s.store.Put(&core.Resource{Cloud: "gcp", ID: id, Type: TypeGKECluster, Name: "c", Location: "us-central1-a",
		Body: []byte(`{"name":"c","status":"RUNNING"}`)})
	job := "projects/nimbus-local/locations/us-central1/jobs/j"
	s.store.Put(&core.Resource{Cloud: "gcp", ID: job, Type: TypeRunJob, Name: "j", Location: "us-central1", Body: []byte(`{"name":"` + job + `"}`)})
	for name, role := range map[string]string{"x-server": "server", "x-agent-1": "agent"} {
		if _, err := f.Run(context.Background(), clusterContainer(id, name, role)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Run(context.Background(), docker.RunOptions{Name: "exec", Image: "x", Labels: map[string]string{
		docker.LabelResource: job + "/executions/j-1", docker.LabelRole: "job"}}); err != nil {
		t.Fatal(err)
	}
	f.SetUnavailable(true)
	must(t, s, http.MethodDelete, clusterPath+"/c", "")
	must(t, s, http.MethodDelete, "/v2/"+job, "")
	if !waitFor(func() bool { return !s.store.Exists(id) && !s.store.Exists(job) }) || len(f.Containers()) != 3 {
		t.Fatalf("cluster %v, job %v, containers %v", s.store.Exists(id), s.store.Exists(job), f.Containers())
	}
	dockerIsBack(t, s, f)
	if left := f.Containers(); len(left) != 0 {
		t.Errorf("containers left: %v", left)
	}
}

// The cluster stays, so it is scaled and not removed.
func TestAGKENodePoolDeletedWithDockerDown(t *testing.T) {
	s, f := failedClusterServer(t)
	id := s.clusterLink("us-central1-a", "c")
	for name, role := range map[string]string{"x-server": "server", "x-agent-1": "agent"} {
		if _, err := f.Run(context.Background(), clusterContainer(id, name, role)); err != nil {
			t.Fatal(err)
		}
		_ = f.Stop(context.Background(), name) // so there is no drain to wait for
	}
	s.k3s.Put(&k3s.Cluster{ResourceID: id, Name: "c", Container: "x-server", Agents: []string{"x-agent-1"}})
	f.SetUnavailable(true)
	_ = s.rescale("us-central1-a", "c")
	if owed := s.leftovers.Owed(); len(owed) != 1 || owed[0].Name != id {
		t.Fatalf("owed %+v", owed)
	}
	if s.redoInCluster(context.Background(), id, "nodes") == nil {
		t.Error("done with Docker down")
	}
	f.SetUnavailable(false)
	// Its server is stopped, so the node goes and the cluster cannot yet say so.
	if s.redoInCluster(context.Background(), id, "nodes") == nil {
		t.Error("done with a cluster that does not answer")
	}
	if left := f.Containers(); len(left) != 1 || left[0].Name != "x-server" {
		t.Errorf("containers left: %v, want the server alone", left)
	}
	s.k3s.Remove(id)
	if s.redoInCluster(context.Background(), id, "nodes") == nil {
		t.Error("done with a cluster that is not running")
	}
	if err := s.redoInCluster(context.Background(), "gone", "nodes"); err != nil {
		t.Errorf("a cluster that has gone: %v", err)
	}
}
