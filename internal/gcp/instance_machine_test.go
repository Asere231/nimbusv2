package gcp

import (
	"context"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

func TestAnInstanceWithTheKeyIsAVirtualMachine(t *testing.T) {
	s, f := instanceServer(t)
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"] = true
	makeInstanceNetwork(t, s)
	body := strings.Replace(insertInstanceBody, "debian-cloud/global/images/debian-12", "ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64", 1)
	body = strings.Replace(body, `"items": [`, `"items": [{"key": "nimbus-vm", "value": "true"},`, 1)
	must(t, s, "POST", zonePath+"/instances", body)
	waitForInstanceStatus(t, s, "web", "RUNNING")
	got := must(t, s, "GET", zonePath+"/instances/web", "")
	machine, _ := got["nimbusMachine"].(map[string]any)
	if machine["system"] != "ubuntu-24.04" {
		t.Fatal(machine)
	}
	opts, _ := f.RunOptionsFor(str(got["nimbusContainer"]))
	if opts.Env["NIMBUS_METADATA_NAME"] != "metadata.google.internal" || opts.Env["NIMBUS_SEED_LOGINS"] == "" {
		t.Error(opts.Env)
	}

	// The same machine is switched on again, and not another in its place.
	must(t, s, "POST", zonePath+"/instances/web/stop", "")
	waitForInstanceStatus(t, s, "web", "TERMINATED")
	must(t, s, "POST", zonePath+"/instances/web/start", "")
	waitForInstanceStatus(t, s, "web", "RUNNING")
	if n := len(f.Runs); n != 1 {
		t.Error("containers made:", n)
	}
	_ = f.Stop(context.Background(), str(got["nimbusContainer"]))
	s.machineOff(str(got["selfLink"]))
	waitForInstanceStatus(t, s, "web", "TERMINATED")
}

// What an adopted instance does not say of itself is in the store: one whose image
// changes after a restart is the virtual machine that it asks to be.
func TestAnotherImageAfterARestartIsAMachine(t *testing.T) {
	s, f := instanceServer(t)
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"], f.Images["alpine:3.20"] = true, true
	makeInstanceNetwork(t, s)
	must(t, s, "POST", zonePath+"/instances", strings.Replace(insertInstanceBody, `"items": [`, `"items": [{"key": "nimbus-vm", "value": "true"}, {"key": "`+instanceImageKey+`", "value": "alpine:3.20"},`, 1))
	waitForInstanceStatus(t, s, "web", "RUNNING")
	got := must(t, s, "GET", zonePath+"/instances/web", "")
	if m, _ := got["nimbusMachine"].(map[string]any); m["kind"] != "container" {
		t.Fatal(m)
	}
	s.vms.Get(str(got["selfLink"])).Machine = "" // as it is once it is adopted
	fingerprint := str(got["metadata"].(map[string]any)["fingerprint"])
	must(t, s, "POST", zonePath+"/instances/web/stop", "")
	waitForInstanceStatus(t, s, "web", "TERMINATED")
	must(t, s, "POST", zonePath+"/instances/web/setMetadata", `{"fingerprint": "`+fingerprint+`", "items": [{"key": "nimbus-vm", "value": "true"}, {"key": "`+instanceImageKey+`", "value": "ubuntu:24.04"}]}`)
	must(t, s, "POST", zonePath+"/instances/web/start", "")
	waitForInstanceStatus(t, s, "web", "RUNNING")
	got = must(t, s, "GET", zonePath+"/instances/web", "")
	if m, _ := got["nimbusMachine"].(map[string]any); m["system"] != "ubuntu-24.04" {
		t.Error(m)
	}
}
