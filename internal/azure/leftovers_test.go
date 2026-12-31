package azure

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/k3s/k3stest"
)

// Deletes with Docker down. They go ahead, and what was running is removed when
// Docker is back: until 2026-12-26 the record went and the container ran on
// with nothing that knew of it.

// eventuallyGone waits for a delete that Docker cannot answer.
func eventuallyGone(t *testing.T, s *Server, id string) {
	t.Helper()
	for i := 0; s.store.Exists(id); i++ {
		if i > 500 {
			t.Fatalf("%s is still there", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// back has Docker answer, and somebody ask it something.
func back(t *testing.T, s *Server, f *docker.Fake) {
	t.Helper()
	f.SetUnavailable(false)
	if err := s.docker.Available(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestADeleteWithDockerDownIsFinishedWhenItIsBack(t *testing.T) {
	for _, d := range deletables {
		for _, root := range []string{d.id(), delRG} {
			srv, s, f := newAKSTestServer(t)
			d.seed(t, s, f)
			there := len(f.Containers())
			f.SetUnavailable(true)
			del(t, srv, root)
			eventuallyGone(t, s, root)
			if len(f.Containers()) != there || len(s.leftovers.Owed()) == 0 {
				t.Errorf("%s: %d containers and %d owed with Docker down", d.name, len(f.Containers()), len(s.leftovers.Owed()))
			}
			back(t, s, f)
			nothingLeft(t, d.name+" "+root, s, f, d)
			owed := slices.DeleteFunc(s.leftovers.Owed(), func(d docker.Debt) bool { return docker.IsDiskRedo(d.What) }) // which only the poll does
			if len(owed) != 0 {
				t.Errorf("%s: still owed %+v", d.name, owed)
			}
		}
	}
}

func TestAClusterAndAJobDeletedWithDockerDown(t *testing.T) {
	srv, s, f := newAKSTestServer(t)
	job := delRG + "/providers/" + typeJob + "/j"
	s.store.Put(&core.Resource{Cloud: "azure", ID: delRG, Type: "Microsoft.Resources/resourceGroups", Name: "rg", ParentID: sub, Body: []byte(`{}`)})
	s.store.Put(&core.Resource{Cloud: "azure", ID: job, Type: typeJob, Name: "j", ParentID: delRG, Body: []byte(`{}`)})
	s.store.Put(&core.Resource{Cloud: "azure", ID: delCluster, Type: typeManagedCluster, Name: "c", ParentID: delRG,
		Body: []byte(`{"properties":{"provisioningState":"Succeeded","agentPoolProfiles":[{"name":"one","count":2}]}}`)})
	k3stest.New(t, f).Run("nimbus-aks", delCluster, "c", 1)
	if _, err := f.Run(context.Background(), docker.RunOptions{Name: "nimbus-job-x", Image: "x", Labels: map[string]string{
		docker.LabelResource: job + "/executions/1", docker.LabelRole: "job"}}); err != nil {
		t.Fatal(err)
	}
	f.SetUnavailable(true)
	del(t, srv, delCluster)
	del(t, srv, job)
	eventuallyGone(t, s, delCluster)
	eventuallyGone(t, s, job)
	back(t, s, f)
	if left := f.Containers(); len(left) != 0 {
		t.Errorf("containers left: %v", left)
	}
}

// The cluster stays, so it is scaled and not removed.
func TestANodePoolDeletedWithDockerDown(t *testing.T) {
	s, f, call := twoPools(t, "Succeeded", "Succeeded", false)
	s.leftovers.OnRedo("azure", s.redoInCluster) // as Start does
	f.SetUnavailable(true)
	call("DELETE", delCluster+"/agentPools/two")
	eventuallyGone(t, s, delCluster+"/agentPools/two")
	if len(f.Containers()) != 4 {
		t.Fatalf("%d nodes with Docker down, want all 4", len(f.Containers()))
	}
	f.SetUnavailable(false)
	for i := 0; len(s.leftovers.Owed()) != 0 && i < 1000; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	checkOnePoolLeft(t, "Docker is back", s, f)
	s.k3s.Remove(delCluster)
	if s.redoInCluster(context.Background(), delCluster, "nodes") == nil {
		t.Error("done with a cluster that is not running")
	}
	if err := s.redoInCluster(context.Background(), delCluster+"-gone", "nodes"); err != nil {
		t.Errorf("a cluster that has gone: %v", err)
	}
}

// A resource of the same name made with Docker down, or as soon as it is back,
// is not the one that was deleted.
func TestAResourceMadeAgainAfterADeleteWithDockerDown(t *testing.T) {
	srv, s, f := newAKSTestServer(t)
	d := deletables[4]
	d.seed(t, s, f)
	old := f.Containers()[0].ID
	f.SetUnavailable(true)
	del(t, srv, d.id())
	eventuallyGone(t, s, d.id())
	f.SetUnavailable(false)
	vm := map[string]any{"location": "eastus", "properties": map[string]any{
		"storageProfile": map[string]any{"imageReference": map[string]any{"publisher": "Debian", "offer": "debian-12", "sku": "12"}},
		"osProfile":      map[string]any{"adminUsername": "u"}}}
	if code, body := do(t, srv, "PUT", d.id(), vm); code >= 300 {
		t.Fatalf("PUT = %d %v", code, body)
	}
	s.waitForProvisions()
	left := f.Containers()
	if len(left) != 1 || left[0].ID == old {
		t.Errorf("containers %v, want one that is new", left)
	}
}
