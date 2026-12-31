package vm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func machineEngine(t *testing.T) (*Engine, *docker.Fake, string) {
	t.Helper()
	dir := t.TempDir()
	f := docker.NewFakeFor(t)
	f.Images["ubuntu:24.04"], f.Images["debian:12"], f.Images["alpine:3.20"], f.Images[MachineImage] = true, true, true, true
	f.EndOutput = "x86_64\n"
	f.LogOnRun = func(string) string { return machineStarted }
	return New(Config{NamePrefix: "nimbus-test", Machines: dir}, f), f, dir
}

func putSystem(t *testing.T, dir, sum string) string {
	t.Helper()
	file := filepath.Join(dir, "ubuntu-24.04-amd64-"+sum+".img")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func seed(t *testing.T, opts docker.RunOptions, name string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(opts.Env[name])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(b)
}

// Whatever keeps a machine from being one, the instance runs, and says what.
func TestAnInstanceThatCannotBeAMachineIsAContainerThatSaysSo(t *testing.T) {
	for _, c := range []struct {
		name, asked, image, why string
		change                  func(f *docker.Fake, dir string)
	}{
		{"not asked for", "", "ubuntu:24.04", "", nil},
		{"asked not to be", "False", "ubuntu:24.04", "", nil},
		{"nothing downloaded", "true", "ubuntu:24.04", "nimbus vm get ubuntu-24.04", nil},
		{"no QEMU", "true", "ubuntu:24.04", "nimbus vm get ubuntu-24.04", func(f *docker.Fake, dir string) {
			putSystem(t, dir, "a")
			delete(f.Images, MachineImage)
		}},
		{"another system", "true", "alpine:3.20", "no virtual machine of alpine:3.20", func(_ *docker.Fake, dir string) { putSystem(t, dir, "a") }},
		{"a system there is not", "windows", "ubuntu:24.04", "no virtual machine of windows", nil},
		{"a Mac with Apple silicon", "true", "debian:12", "aarch64", func(f *docker.Fake, _ string) { f.EndOutput = "aarch64\n" }},
		{"a Mac that has the other one", "true", "ubuntu:24.04", "nimbus vm get ubuntu-24.04", func(f *docker.Fake, dir string) {
			putSystem(t, dir, "a")
			f.EndOutput = "aarch64\n"
		}},
		{"Docker refuses", "true", "ubuntu:24.04", "log says why", func(f *docker.Fake, dir string) {
			putSystem(t, dir, "a")
			f.FailEnd = errors.New("a very long command: no")
		}},
	} {
		e, f, dir := machineEngine(t)
		if c.change != nil {
			c.change(f, dir)
		}
		i := &Instance{ResourceID: "i-1", Name: "web", Image: c.image, Machine: c.asked}
		if err := e.Start(context.Background(), i); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		opts, _ := f.RunOptionsFor(i.Container)
		state := e.State(i)
		if opts.Image != c.image || opts.Args[0] != "/bin/sh" {
			t.Errorf("%s: it runs %s %v", c.name, opts.Image, opts.Args[0])
		}
		switch {
		case c.why == "" && state != nil:
			t.Errorf("%s: %+v", c.name, state)
		case c.why != "" && (state == nil || state.Kind != "container" || !strings.Contains(state.Note, c.why) || len(state.Note) > 200):
			t.Errorf("%s: %+v, want %q", c.name, state, c.why)
		}
	}
}

func TestAMachineBootsWithWhatItsCloudGivesIt(t *testing.T) {
	e, f, dir := machineEngine(t)
	putSystem(t, dir, "old")
	newer := putSystem(t, dir, "new")
	_ = os.Chtimes(filepath.Join(dir, "ubuntu-24.04-amd64-old.img"), time.Unix(1, 0), time.Unix(1, 0))
	e.cfg.Size = func(string) (float64, int) { return 2, 1024 }
	i := &Instance{ResourceID: "i-1", Name: "Web Server", Image: "ubuntu:24.04", Machine: "true",
		CloudInit: "#cloud-config\n{}", MetadataName: "metadata.example", StartupInMetadata: true,
		Env: map[string]string{"A": "b c", "BAD": "x\"\ny"}}
	e.cfg.Logins = func(string) []Login {
		return []Login{{"ubuntu", "ssh-ed25519 AAAA one"}, {"ada", "ssh-ed25519 BBBB two"}, {"eve\nroot", "x"}, {"root", "x"}}
	}
	if err := e.Start(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	opts, _ := f.RunOptionsFor(i.Container)
	if opts.Image != MachineImage || opts.VolumesRO[newer] != "/system.img" || !slices.Equal(opts.Devices, []string{"/dev/kvm"}) ||
		!slices.Equal(opts.CapDrop, []string{"ALL"}) || opts.Privileged || opts.Memory != 1536<<20 || opts.CPUs != 2 || opts.StopTimeout < 30*time.Second {
		t.Errorf("%+v", opts)
	}
	if meta := seed(t, opts, "NIMBUS_SEED_META"); meta != `{"instance-id":"i-1","local-hostname":"webserver"}`+"\n" {
		t.Error(meta)
	}
	if got := seed(t, opts, "NIMBUS_SEED_LOGINS"); got != "ubuntu\tssh-ed25519 AAAA one\nada\tssh-ed25519 BBBB two\n" {
		t.Errorf("%q", got)
	}
	if got := seed(t, opts, "NIMBUS_SEED_USER"); got != i.CloudInit {
		t.Errorf("%q", got)
	}
	if got := seed(t, opts, "NIMBUS_SEED_ENV"); got != "A=\"b c\"\n" {
		t.Errorf("%q", got)
	}
	if got := seed(t, opts, "NIMBUS_SEED_BOOT"); !strings.Contains(got, "attributes/startup-script") {
		t.Error("nothing runs the startup script")
	}
	if s := e.State(i); s == nil || *s != (MachineState{Kind: "virtual machine", System: "ubuntu-24.04"}) {
		t.Errorf("%+v", s)
	}
	for _, o := range opts.SecurityOpt {
		if file, ok := strings.CutPrefix(o, "seccomp="); ok {
			if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), `"ptrace"`) {
				t.Error("docker cannot read the list of system calls:", err)
			}
		}
	}

	// A command goes into it, and a restart of Nimbus knows it for one.
	f.ExecOutput["guest true"] = []byte("ok")
	if _, err := e.Exec(context.Background(), i, "true"); err != nil {
		t.Error(err)
	}
	again := New(Config{NamePrefix: "nimbus-test", Machines: dir}, f)
	again.Reattach(context.Background(), nil)
	if m := again.Get("i-1"); m == nil || m.System != "ubuntu-24.04" || m.Image != "ubuntu:24.04" {
		t.Errorf("%+v", m)
	} else if s := again.State(m); s.Note != "" {
		t.Error("it has KVM, and is said to have", s.Note)
	}
}

// On a Mac with Apple silicon Docker's machine is arm64 and has no KVM: the machine
// is one of the system's own for arm64, and never the one for x86-64 beside it.
func TestAMachineIsOfTheArchitectureOfDockersOwn(t *testing.T) {
	e, f, dir := machineEngine(t)
	putSystem(t, dir, "a")
	arm := filepath.Join(dir, "ubuntu-24.04-arm64-a.img")
	if err := os.WriteFile(arm, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.EndOutput, f.FailEndWhen = "aarch64\n", func(o docker.RunOptions) bool { return len(o.Devices) > 0 }
	i := &Instance{ResourceID: "i-1", Name: "web", Image: "ubuntu:24.04", Machine: "true"}
	if err := e.Start(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	opts, _ := f.RunOptionsFor(i.Container)
	if s := e.State(i); s == nil || s.Kind != "virtual machine" || !strings.Contains(s.Note, "slow") || opts.VolumesRO[arm] != "/system.img" || len(opts.VolumesRO) != 1 {
		t.Errorf("%+v %v", s, opts.VolumesRO)
	}
	for _, s := range Systems {
		if _, ok := s.For("riscv64"); ok {
			t.Error(s.Name, "is for anything")
		}
		if x, ok := s.For("x86_64"); !ok || x != s {
			t.Errorf("%+v", x)
		}
		if a, ok := s.For("arm64"); ok && (a.Arch != "arm64" || !strings.Contains(a.URL, "arm64") || a.Name != s.Name) {
			t.Errorf("%+v", a)
		}
	}
}

// Every one that starts beside others finds a whole list of system calls.
func TestMachinesThatStartTogetherShareAWholeList(t *testing.T) {
	e := New(Config{Machines: t.TempDir()}, docker.NewFakeFor(t))
	want := machineFile("seccomp.json")
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := e.seccompFile()
			if got, rerr := os.ReadFile(path); err != nil || rerr != nil || string(got) != want {
				t.Error(err, rerr, len(got))
			}
		}()
	}
	wg.Wait()
}

func TestAMachineWhoseContainerDiesHasNotStarted(t *testing.T) {
	e, f, dir := machineEngine(t)
	putSystem(t, dir, "a")
	i := &Instance{ResourceID: "i-1", Name: "web", Image: "ubuntu:24.04", Machine: "true"}
	f.LogOnRun = func(name string) string {
		go func() { _ = f.Stop(context.Background(), name) }()
		return "Couldn't create user namespace"
	}
	if err := e.Start(context.Background(), i); err == nil || !strings.Contains(err.Error(), "user namespace") {
		t.Error(err)
	}
	if e.Get("i-1") != nil {
		t.Error("it is kept as one that runs")
	}
}

func TestWithoutKVMAMachineIsSlowAndSaysSo(t *testing.T) {
	e, f, dir := machineEngine(t)
	putSystem(t, dir, "a")
	f.FailEndWhen = func(o docker.RunOptions) bool { return len(o.Devices) > 0 }
	i := &Instance{ResourceID: "i-1", Name: "web", Image: "alpine", Machine: "Ubuntu-24.04"}
	if err := e.Start(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	opts, _ := f.RunOptionsFor(i.Container)
	if s := e.State(i); s == nil || s.Kind != "virtual machine" || !strings.Contains(s.Note, "slow") || len(opts.Devices) != 0 {
		t.Errorf("%+v", s)
	}
	again := New(Config{NamePrefix: "nimbus-test", Machines: dir}, f)
	again.Reattach(context.Background(), nil)
	if s := again.State(again.Get("i-1")); s == nil || !strings.Contains(s.Note, "slow") {
		t.Errorf("after a restart: %+v", s)
	}
}

func TestAMachineThatSwitchesItselfOffIsReported(t *testing.T) {
	e, f, dir := machineEngine(t)
	putSystem(t, dir, "a")
	off := make(chan string, 4)
	e.cfg.Off = func(id string) { off <- id }
	ctx := context.Background()
	one := &Instance{ResourceID: "i-1", Name: "one", Image: "ubuntu:24.04", Machine: "true"}
	two := &Instance{ResourceID: "i-2", Name: "two", Image: "ubuntu:24.04", Machine: "true"}
	for _, i := range []*Instance{one, two} {
		if err := e.Start(ctx, i); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Stop(ctx, two); err != nil { // which is no news
		t.Fatal(err)
	}
	_ = f.Stop(ctx, one.Container)
	select {
	case id := <-off:
		if id != "i-1" {
			t.Error(id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nobody was told")
	}
	time.Sleep(2500 * time.Millisecond)
	if len(off) != 0 {
		t.Error("and one that Nimbus stopped was reported too:", <-off)
	}
}

// What confines a machine's container: Docker's own list of system calls, which
// refuses what it does not name, and QEMU as nobody.
func TestAMachineIsConfined(t *testing.T) {
	var list struct {
		DefaultAction string `json:"defaultAction"`
	}
	if err := json.Unmarshal([]byte(machineFile("seccomp.json")), &list); err != nil || list.DefaultAction != "SCMP_ACT_ERRNO" {
		t.Error(list, err)
	}
	if s := string(machineFile("machine")); !strings.Contains(s, "-run-with user=nobody -sandbox on,") {
		t.Error("QEMU is root")
	}
}

// Two engines, as two clouds have, may ask in one tick of the clock.
func TestTwoChecksOfTheHostHaveTwoNames(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.EndOutput = "x86_64\n"
	for range 50 {
		if _, _, err := New(Config{NamePrefix: "nimbus-test"}, f).hostOf(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, r := range f.Ended {
		if seen[r.Name] {
			t.Fatal("twice:", r.Name)
		}
		seen[r.Name] = true
	}
	if len(seen) != 50 {
		t.Error(len(seen), "checks")
	}
}

// Docker before 26 mounts no part of a volume, and a machine starts all the same.
func TestAnOldDockerGivesNoDisks(t *testing.T) {
	f := docker.NewFakeFor(t)
	dir := t.TempDir()
	for _, s := range Systems {
		if err := os.WriteFile(filepath.Join(dir, s.Name+"-"+s.Arch+"-test.img"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.Images[MachineImage], f.Images["ubuntu:24.04"], f.EndOutput = true, true, "x86_64\n"
	f.LogOnRun = func(string) string { return "nimbus: a virtual machine with 2 CPUs" }
	refused := errors.New(`docker run --mount type=volume,volume-subpath=at/x: it did not start`)
	f.FailRunNext = []error{refused}
	code := 0
	f.ExecStreamFunc = func(_ string, cmd []string, in io.Reader, _, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in)
		if strings.Contains(strings.Join(cmd, " "), "device_add") {
			return code
		}
		return 0
	}
	var has []Disk
	e := New(Config{NamePrefix: "old", Machines: dir, DiskVolume: "v", Disks: func(string) []Disk { return has }}, f)
	i := &Instance{ResourceID: "i-1", Name: "one", Image: "ubuntu:24.04", Machine: "true"}
	// Something else went wrong, with the option in the text of the error.
	if err := e.Start(context.Background(), i); err == nil || !e.keepsDisks() {
		t.Fatal(err, "and this Docker is taken for an old one")
	}
	f.FailRunNext = []error{refused}
	f.FailEndWhen = func(o docker.RunOptions) bool { return len(o.Mounts) > 0 }
	if err := e.Start(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	if last, _ := f.LastRunOptionsFor(i.Container); len(last.Mounts) != 0 || last.Env["NIMBUS_SEED_DISKS"] != "" || !strings.Contains(e.DiskNote("i-1"), "Docker 26") {
		t.Errorf("%+v %q", last.Mounts, e.DiskNote("i-1"))
	}

	// A machine from before there were disks is as it should be without any.
	e.oldDocker.Store(false)
	code = madeWithoutDisks
	if err := e.SettleDisks(context.Background(), "i-1"); err != nil {
		t.Error(err)
	}
	has = []Disk{{ID: "d", GB: 1}}
	if err := e.SettleDisks(context.Background(), "i-1"); err == nil {
		t.Error("it is said to have a disk")
	}
}

// Debian 13 needs a graphics card to start. Its slot is said, as the name of a network
// card is of its slot, and a machine from before keeps that name on its disk.
func TestAMachineHasAGraphicsCardInASlotOfItsOwn(t *testing.T) {
	if s := machineFile("machine"); !strings.Contains(s, "-machine q35 -device VGA,addr=1e ") || strings.Contains(s, "-vga ") {
		t.Error("it has none, or one that moves the others")
	}
}

// Each cloud has an engine, and they start their first machines at once.
func TestThreeEnginesWriteTheListOfSystemCallsAtOnce(t *testing.T) {
	want := []byte(machineFile("seccomp.json"))
	for round := range 40 {
		dir := t.TempDir()
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				path, err := New(Config{Machines: dir}, docker.NewFake()).seccompFile()
				if err != nil {
					t.Errorf("round %d: %v", round, err)
					return
				}
				if had, err := os.ReadFile(path); err != nil || !bytes.Equal(had, want) {
					t.Errorf("round %d: it is not whole: %v", round, err)
				}
			}()
		}
		wg.Wait()
		if left, _ := os.ReadDir(dir); len(left) != 1 {
			t.Errorf("%d files", len(left))
		}
	}
}
