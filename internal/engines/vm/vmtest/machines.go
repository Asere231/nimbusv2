package vmtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

// Machines is a directory with the systems there are, and has the Fake run them.
func Machines(t *testing.T, f *docker.Fake) string {
	t.Helper()
	dir := t.TempDir()
	for _, s := range vm.Systems {
		if err := os.WriteFile(filepath.Join(dir, s.Name+"-"+s.Arch+"-test.img"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.Images[vm.MachineImage] = true
	f.EndOutput = "x86_64\n"
	f.LogOnRun = func(string) string { return "nimbus: a virtual machine with 2 CPUs" }
	return dir
}

// Laid is how often a machine was given its list of disks.
func Laid(f *docker.Fake, machine string) (n int) {
	for _, r := range f.AllEnded() {
		if r.Env["NIMBUS_AT"] == vm.DiskSerial(machine) && r.Env["NIMBUS_DISKS"] != "" {
			n++
		}
	}
	return n
}

// Emptied says whether what was on a disk was removed.
func Emptied(f *docker.Fake, disk string) bool {
	for _, r := range f.AllEnded() {
		for _, d := range strings.Fields(r.Env["NIMBUS_DISK"]) {
			if d == vm.DiskSerial(disk) {
				return true
			}
		}
	}
	return false
}
