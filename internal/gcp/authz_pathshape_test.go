package gcp

import (
	"net/http/httptest"
	"testing"
)

// What a path is judged as and what it does are one reading of it. With more
// after the verb, a call that stops an instance was judged as one that waits for
// an operation, and an object named b/x/iam as another bucket's policy.
func TestAPathIsJudgedAsWhatItDoes(t *testing.T) {
	s := newTestServer(t)
	for _, tail := range []string{"zones/us-central1-a/instances/i/stop", "global/networks/n/addPeering", "regions/r/vpnTunnels/x/setLabels", "zones/z/instances/i/setMetadata"} {
		path := computeBase + tail + "/global/operations/o/wait"
		if code, out := do(t, s, "POST", path, `{}`); code != 404 {
			t.Errorf("%s did something: %d %s", path, code, out)
		}
		r := httptest.NewRequest("POST", path, nil)
		if p, _ := permissionFor(r, pathParts(r.URL.Path)); p == "compute.globalOperations.get" {
			t.Errorf("%s asks to read an operation", path)
		}
	}
	r := httptest.NewRequest("GET", "/storage/v1/b/mine/o/b/other/iam", nil)
	if p, on := permissionFor(r, pathParts(r.URL.Path)); p != "storage.objects.get" || on != "mine/b/other/iam" {
		t.Error(p, on)
	}
	// And what is right goes on working.
	for path, want := range map[string]string{computeBase + "zones/z/operations/o/wait": "compute.zoneOperations.get", computeBase + "global/operations/o/wait": "compute.globalOperations.get"} {
		r := httptest.NewRequest("POST", path, nil)
		if p, _ := permissionFor(r, pathParts(r.URL.Path)); p != want {
			t.Error(path, p)
		}
	}
}
