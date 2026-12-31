package gcp

import (
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Rows of Google's own tables, read 2026-12-27.
func TestMachineTypes(t *testing.T) {
	for name, want := range map[string][2]int{
		"e2-micro": {2, 1024}, "e2-medium": {2, 4096}, "f1-micro": {1, 614}, "e2-standard-4": {4, 16384}, "e2-highcpu-8": {8, 8192},
		"n1-standard-1": {1, 3840}, "n1-highmem-2": {2, 13312}, "n1-highcpu-4": {4, 3686}, "n2-highmem-8": {8, 65536},
		"c2-standard-30": {30, 122880}, "c2d-highcpu-2": {2, 4096}, "c3-highcpu-22": {22, 45056}, "c3-standard-4-lssd": {4, 16384},
		"c4-standard-24": {24, 92160}, "c4-highmem-48": {48, 380928}, "custom-2-5120": {2, 5120}, "e2-custom-4-8192": {4, 8192},
		"a2-highgpu-1g": {}, "m1-megamem-96": {}, "custom-x-y": {}, "e2-custom-4-8192-ext": {}, "c3-standard-192-metal": {}, "": {},
	} {
		if cpus, memory := machineSize(name); cpus != want[0] || memory != want[1] {
			t.Errorf("%s: %d, %d, want %v", name, cpus, memory, want)
		}
	}
}

func TestAnInstanceHasWhatItsTypeSays(t *testing.T) {
	s, f := natServer(t)
	settled(t, s, "POST", natZone, strings.Replace(anInstance("i", onA), `{`, `{"machineType":"zones/us-central1-a/machineTypes/e2-small",`, 1))
	if o := f.Runs[0]; o.CPUs != 2 || o.Memory != 2<<30 {
		t.Error(o.CPUs, o.Memory)
	}
	settled(t, s, "POST", natZone+"/i/stop", "")
	settled(t, s, "POST", natZone+"/i/setMachineType", `{"machineType":"zones/us-central1-a/machineTypes/e2-standard-4"}`)
	settled(t, s, "POST", natZone+"/i/start", "")
	if !sawCall(f, "update --cpus 4 --memory 17179869184 ") {
		t.Error(f.AllCalls())
	}
}

func sawCall(f *docker.Fake, prefix string) bool {
	for _, c := range f.AllCalls() {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}
