package vmtest

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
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
	f.OnEnd = keepDisks()
	return dir
}

// keepDisks stands in for the scripts that work on a volume of disks: it knows which
// disks and which machines' directories are in each, and says when there is nothing.
func keepDisks() func(docker.RunOptions) (string, bool) {
	type volume struct{ disks, machines map[string]bool }
	all := map[string]*volume{}
	return func(o docker.RunOptions) (string, bool) {
		if o.Labels[docker.LabelRole] != "disks" {
			return "", false
		}
		for name := range o.Volumes {
			v := all[name]
			if v == nil {
				v = &volume{map[string]bool{}, map[string]bool{}}
				all[name] = v
			}
			// An empty list is that of a machine without disks.
			at := o.Env["NIMBUS_AT"]
			if table, laid := o.Env["NIMBUS_DISKS"]; laid {
				v.machines[at] = true
				for _, line := range strings.Split(unpack(table), "\n") {
					if f := strings.Fields(line); len(f) > 0 {
						v.disks[f[0]] = true
					}
				}
			} else {
				delete(v.machines, at)
			}
			for _, d := range strings.Fields(o.Env["NIMBUS_DISK"]) {
				delete(v.disks, d)
			}
			if len(v.disks)+len(v.machines) == 0 {
				return "empty\n", true
			}
		}
		return "", true
	}
}

func unpack(s string) string {
	z := strings.HasPrefix(s, "gz:")
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "gz:"))
	if z {
		if r, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
			raw, _ = io.ReadAll(r)
		}
	}
	return string(raw)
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
