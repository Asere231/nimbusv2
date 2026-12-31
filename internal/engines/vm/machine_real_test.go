package vm

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// A real machine, where its system is: NIMBUS_MACHINES is the directory that
// `nimbus vm get` filled.
func TestARealVirtualMachine(t *testing.T) {
	dir := os.Getenv("NIMBUS_MACHINES")
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" || dir == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 and NIMBUS_MACHINES to run it")
	}
	arch, _, err := New(Config{NamePrefix: "nimbus-vmtest", Machines: dir}, docker.NewCLI()).hostOf(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	here := func(s System) bool { s, ok := s.For(arch); return ok && s.Local(dir) != "" }
	if !slices.ContainsFunc(Systems, here) {
		t.Fatal("there is no system for", arch, "in", dir)
	}
	for _, s := range Systems {
		if here(s) {
			t.Run(s.Name, func(t *testing.T) { realMachine(t, dir, s, "") })
			t.Run(s.Name+"-virtio", func(t *testing.T) { realMachine(t, dir, s, "virtio") })
		}
	}
}

func realMachine(t *testing.T, dir string, sys System, bus string) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	off := make(chan string, 1)
	e := New(Config{NamePrefix: "nimbus-vmtest", Machines: dir, Off: func(id string) { off <- id }}, docker.NewCLI())
	var keys atomic.Value
	var taken atomic.Bool // the script, out of the metadata
	i := &Instance{ResourceID: "i-real-" + sys.Name + bus, Name: "real", Image: sys.Image, Machine: "true",
		CloudInit: "#!/bin/sh\necho \"it's `id -un`\" > /root/made\n", Env: map[string]string{"FROM_NIMBUS": "a b"}, StartupInMetadata: true,
		MetadataName: "metadata.google.internal", Metadata: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if taken.Load() || !strings.HasSuffix(r.URL.Path, "/attributes/startup-script") {
				http.NotFound(w, r) // no script is no fault
				return
			}
			fmt.Fprint(w, "#!/bin/sh\necho begun >> /root/begun\n")
		})}
	keys.Store("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAtest ada")
	var disks atomic.Value
	disks.Store([]Disk{{ID: "one", GB: 2, Links: []string{"sdf", "disk/by-id/google-one"}}})
	e.cfg.Disks, e.cfg.DiskVolume = func(string) []Disk { return disks.Load().([]Disk) }, "nimbus-vmtest-disks-"+sys.Name+bus
	e.cfg.DiskBus = bus
	e.cfg.Logins = func(string) []Login { return []Login{{"ada", keys.Load().(string)}} }
	t.Cleanup(func() {
		// The volume goes with the last of what was in it, by the scripts and by Docker.
		ctx := context.Background()
		_ = e.Delete(ctx, i)
		if err := e.DeleteDisk(ctx, "one", "two", "x", "y"); err != nil {
			t.Error(err)
		}
		if there, err := e.docker.VolumePresent(ctx, e.cfg.DiskVolume); err != nil || there {
			t.Errorf("the volume of its disks is left: %v %v", there, err)
		}
		if err := e.DeleteDisk(ctx, "one"); err != nil {
			t.Error(err)
		}
		if there, _ := e.docker.VolumePresent(ctx, e.cfg.DiskVolume); there {
			t.Error("a delete of a disk that is not there made a volume")
		}
		e.removeDisks(ctx)
	})
	if err := e.Start(ctx, i); err != nil {
		t.Fatal(err)
	}
	if i.System == "" {
		t.Fatal(i.WhyContainer)
	}
	t.Logf("%+v", *e.State(i))
	in := func(cmd ...string) string {
		t.Helper()
		out, err := e.Exec(ctx, i, cmd...)
		if err != nil {
			t.Errorf("%q: %v", cmd, err)
		}
		return strings.TrimSpace(string(out))
	}
	in("cloud-init", "status", "--wait")
	version := sys.Name[strings.LastIndex(sys.Name, "-")+1:]
	id := strings.TrimSuffix(sys.Name, "-"+version)
	if id == "amazonlinux" {
		id = "amzn"
	}
	// Of the Red Hat family it is a 9 of the day, such as 9.9.
	if got := in("sh", "-c", ". /etc/os-release; echo $ID ${VERSION_ID}.; id -un "+sys.User); !strings.HasPrefix(got, id+" "+version+".") || !strings.HasSuffix(got, "\n"+sys.User) {
		t.Errorf("it is %q", got)
	}
	host, _ := e.docker.Exec(ctx, i.Container, "uname", "-r")
	if kernel := in("uname", "-r"); kernel == "" || kernel == strings.TrimSpace(string(host)) {
		t.Errorf("its kernel is %q, and Docker's %q", kernel, host)
	}
	for _, c := range [][2]string{
		{"cat /proc/1/comm", "systemd"}, {"cat /root/made", "it's root"}, {"hostname", "real"},
		{"stat -c %U:%a ~ada/.ssh/authorized_keys", "ada:600"}, {"su - ada -c 'sudo id -un; echo $FROM_NIMBUS'", "root\na b"},
		{"getent hosts host.docker.internal | grep -c .", "1"},
		{"systemctl show -p SubState --value ssh.socket ssh.service sshd.service | grep -q -e running -e listening && echo yes", "yes"},
	} {
		if got := in("sh", "-c", c[0]); !strings.HasPrefix(got, c[1]) {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}

	begins := func(boots string) {
		t.Helper()
		if got := in("sh", "-c", "grep -c . /root/begun; true"); got != boots {
			t.Errorf("its startup script ran %q times, and not %s", got, boots)
		}
		if got := in("sh", "-c", "systemctl --failed --no-legend --plain | grep -v '^session-'; true"); got != "" {
			t.Error("what failed in it:", got)
		}
	}
	if got := in("stat", "-c", "%a", "/root/begun"); got != "644" {
		t.Errorf("what its startup script made is %s, which only root can read", got)
	}
	begins("1") // but for the su of this test, which openSUSE calls a session that failed

	// A key that is replaced in the cloud goes, and one of the machine's own stays.
	shadow := in("stat", "-c", "%a", "/etc/shadow")
	in("sh", "-c", "printf mine >> ~ada/.ssh/authorized_keys; rm -rf ~ada/x; ln -s /etc/shadow ~ada/.ssh/.nimbus-keys")
	keys.Store("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAother ada")
	time.Sleep(5 * time.Second)
	if got := in("cat", "/home/ada/.ssh/authorized_keys"); strings.Contains(got, "AAAAtest") || !strings.Contains(got, "AAAAother") || !strings.Contains(got, "mine") {
		t.Errorf("ada's keys: %s", got)
	}
	if got := in("sh", "-c", "mountpoint -q /run/nimbus && echo mounted; stat -c %a /etc/shadow; true"); got != shadow {
		t.Errorf("%q", got)
	}

	// Its disks: one it booted with, one plugged in, one that grows, one taken away.
	in("sh", "-c", "mkfs.ext4 -q /dev/sdf && mkdir -p /data && mount /dev/disk/by-id/google-one /data && echo one > /data/f && sync")
	plug := func(now ...Disk) {
		t.Helper()
		disks.Store(now)
		if err := e.SettleDisks(ctx, i.ResourceID); err != nil {
			t.Error(err)
		}
	}
	one, two := Disk{ID: "one", GB: 2, Links: []string{"sdf", "disk/by-id/google-one"}}, Disk{ID: "two", GB: 3, ReadOnly: true, Links: []string{"sdg"}}
	plug(one, two)
	if got := in("sh", "-c", "for n in 1 2 3 4 5 6 7 8 9 10; do [ -b /dev/sdg ] && break; sleep 1; done; [ -b /dev/sdg ] && lsblk -bdno SIZE,RO /dev/sdg | xargs"); got != "3221225472 1" {
		t.Errorf("the one plugged in: %q", got)
	}
	if bus != "" { // where a disk may be called what the kernel calls its SCSI disks
		x, y := Disk{ID: "x", GB: 5, Links: []string{"sda"}}, Disk{ID: "y", GB: 6, Links: []string{"sdb"}}
		plug(one, two, y)
		plug(one, two, y, x)
		if got := in("sh", "-c", "for n in 1 2 3 4 5 6 7 8 9 10; do [ -b /dev/sda ] && [ -b /dev/sdb ] && break; sleep 1; done; for d in sda sdb; do lsblk -bdno SIZE /dev/$d; done | xargs"); got != "5368709120 6442450944" {
			t.Errorf("sda and sdb are %q", got)
		}
		plug(one)
		plug(one, x) // in a slot that another had
	}
	one.GB = 4
	plug(one)
	if got := in("sh", "-c", "sleep 1; cat /data/f; resize2fs /dev/sdf >/dev/null 2>&1; df -BG --output=size /data | tail -1 | xargs; lsblk -dno SERIAL | grep -c ^n"); got != "one\n4G\n1" {
		t.Errorf("grown, and the other gone: %q", got)
	}

	// It starts itself again: what goes stays gone.
	first := in("cat", "/proc/sys/kernel/random/boot_id")
	in("sh", "-c", "systemd-run --on-active=1 --timer-property=AccuracySec=100ms systemctl reboot; true")
	again := first
	for deadline := time.Now().Add(time.Minute); again == first && time.Now().Before(deadline); time.Sleep(time.Second) {
		if out, err := e.Exec(ctx, i, "cat", "/proc/sys/kernel/random/boot_id"); err == nil {
			again = strings.TrimSpace(string(out))
		}
	}
	if again == first {
		t.Error("it did not start itself again")
	}
	if got := in("cat", "/home/ada/.ssh/authorized_keys"); strings.Contains(got, "AAAAtest") || !strings.Contains(got, "AAAAother") {
		t.Errorf("after a reboot, ada's keys: %s", got)
	}
	in("cloud-init", "status", "--wait")
	begins("2")
	// Where a key cannot be taken away, nobody is told that it was.
	in("sh", "-c", "chattr +i ~ada/.ssh/authorized_keys")
	keys.Store("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAthird ada")
	if err := e.syncLogins(ctx, i); err == nil {
		t.Error("a key that stayed was called gone")
	}
	in("sh", "-c", "chattr -i ~ada/.ssh/authorized_keys")
	if err := e.syncLogins(ctx, i); err != nil {
		t.Error(err)
	}
	if got := in("cat", "/home/ada/.ssh/authorized_keys"); strings.Contains(got, "AAAAother") || !strings.Contains(got, "AAAAthird") || !strings.Contains(got, "mine") {
		t.Errorf("behind a last line with no end, ada's keys: %s", got)
	}

	in("sh", "-c", "echo kept > /root/kept") // not synced: a machine is shut down, and not unplugged
	begun := time.Now()
	if err := e.Stop(ctx, i); err != nil {
		t.Fatal(err)
	}
	t.Log("off after", time.Since(begun).Round(time.Second))
	if out, _ := e.Logs(ctx, i, time.Time{}); !strings.Contains(string(out), "Power down") {
		t.Error("it was not shut down")
	}
	taken.Store(true)
	if err := e.Resume(ctx, i); err != nil {
		t.Fatal(err)
	}
	if got := in("sh", "-c", "mkdir -p /data; mount /dev/sdf /data; cat /data/f"); got != "one" {
		t.Errorf("after it was off, its other disk has %q", got)
	}
	if got := in("cat", "/root/kept"); got != "kept" {
		t.Errorf("its disk has %q", got)
	}
	in("cloud-init", "status", "--wait")
	begins("2")
	_, _ = e.Exec(ctx, i, "systemctl", "poweroff") // which may take the connection with it
	select {
	case <-off:
	case <-time.After(time.Minute):
		t.Error("nobody was told that it switched itself off")
	}
}
