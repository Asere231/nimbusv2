package vm

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Virtual machines.
//
// An instance that asks for it is a real machine: QEMU, in a container, boots a
// distribution's own cloud image, with its own kernel, systemd, cloud-init and
// SSH server. The container stays what the engine works with. It is on the
// cloud's network, and passt gives the machine that network by ordinary sockets,
// so what filters an instance filters a machine. Its disk is in the container.
//
// It is never the default. It needs two downloads that a person asks for
// (`nimbus vm get`), and where it cannot be, the instance is a container as ever
// and says why.

//go:embed machine
var machineFiles embed.FS

// MachineImage is the container image a machine runs in. Another number is
// another image: change it with anything in machine/ that goes into it.
const MachineImage = "nimbus/machine:1"

// machinePorts are the ports, TCP and UDP, that a machine can be reached at.
// Each is an open socket of some kilobytes, whether or not anything uses it.
const machinePorts = "1-12000,27017-27019"

// machineOverhead is what QEMU has besides the machine's own memory.
const machineOverhead = 512 << 20

// System is an operating system that a machine can have.
type System struct {
	Name, Title string
	Image       string // the container image that stands for it otherwise
	User        string // who its cloud image has
	EC2User     string // who its own AMI has, where that is another
	Arch        string
	URL, Sums   string // the image, and the list its checksum is in; * is what differs between releases
	ArmURL      string // the same for arm64, where a machine of it has booted; its checksum is in Sums too
}

// For is the system for the architecture of Docker's own machine, in Docker's word
// or the kernel's. Another one would be emulated from the first instruction to the
// last, and QEMU for it is not in the image.
func (s System) For(arch string) (System, bool) {
	switch arch {
	case "amd64", "x86_64":
		return s, true
	case "arm64", "aarch64":
		if s.ArmURL != "" {
			s.Arch, s.URL, s.ArmURL = "arm64", s.ArmURL, ""
			return s, true
		}
	}
	return s, false
}

// Systems are those there are.
var Systems = []System{{
	Name: "ubuntu-24.04", Title: "Ubuntu 24.04 LTS (minimal cloud image)", Image: "ubuntu:24.04", User: "ubuntu", Arch: "amd64",
	URL:  "https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-amd64.img",
	Sums: "https://cloud-images.ubuntu.com/minimal/releases/noble/release/SHA256SUMS",

	ArmURL: "https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-arm64.img",
}, {
	Name: "ubuntu-22.04", Title: "Ubuntu 22.04 LTS (minimal cloud image)", Image: "ubuntu:22.04", User: "ubuntu", Arch: "amd64",
	URL:  "https://cloud-images.ubuntu.com/minimal/releases/jammy/release/ubuntu-22.04-minimal-cloudimg-amd64.img",
	Sums: "https://cloud-images.ubuntu.com/minimal/releases/jammy/release/SHA256SUMS",
}, {
	Name: "debian-12", Title: "Debian 12 (generic cloud image)", Image: "debian:12", User: "debian", EC2User: "admin", Arch: "amd64",
	URL:  "https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2",
	Sums: "https://cloud.debian.org/images/cloud/bookworm/latest/SHA512SUMS",
}, {
	Name: "ubuntu-26.04", Title: "Ubuntu 26.04 LTS (minimal cloud image)", Image: "ubuntu:26.04", User: "ubuntu", Arch: "amd64",
	URL:  "https://cloud-images.ubuntu.com/minimal/releases/resolute/release/ubuntu-26.04-minimal-cloudimg-amd64.img",
	Sums: "https://cloud-images.ubuntu.com/minimal/releases/resolute/release/SHA256SUMS",
}, {
	Name: "debian-13", Title: "Debian 13 (generic cloud image)", Image: "debian:13", User: "debian", EC2User: "admin", Arch: "amd64",
	URL:  "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2",
	Sums: "https://cloud.debian.org/images/cloud/trixie/latest/SHA512SUMS",
}, {
	Name: "debian-11", Title: "Debian 11 (generic cloud image)", Image: "debian:11", User: "debian", EC2User: "admin", Arch: "amd64",
	URL:  "https://cloud.debian.org/images/cloud/bullseye/latest/debian-11-genericcloud-amd64.qcow2",
	Sums: "https://cloud.debian.org/images/cloud/bullseye/latest/SHA512SUMS",
}, {
	Name: "rocky-10", Title: "Rocky Linux 10 (GenericCloud)", Image: "rockylinux/rockylinux:10", User: "rocky", Arch: "amd64",
	URL:  "https://download.rockylinux.org/pub/rocky/10/images/x86_64/Rocky-10-GenericCloud-Base.latest.x86_64.qcow2",
	Sums: "https://download.rockylinux.org/pub/rocky/10/images/x86_64/CHECKSUM",
}, {
	Name: "rocky-9", Title: "Rocky Linux 9 (GenericCloud)", Image: "rockylinux:9", User: "rocky", Arch: "amd64",
	URL:  "https://download.rockylinux.org/pub/rocky/9/images/x86_64/Rocky-9-GenericCloud-Base.latest.x86_64.qcow2",
	Sums: "https://download.rockylinux.org/pub/rocky/9/images/x86_64/CHECKSUM",
}, {
	Name: "almalinux-9", Title: "AlmaLinux 9 (GenericCloud)", Image: "almalinux:9", User: "almalinux", EC2User: "ec2-user", Arch: "amd64",
	URL:  "https://repo.almalinux.org/almalinux/9/cloud/x86_64/images/AlmaLinux-9-GenericCloud-latest.x86_64.qcow2",
	Sums: "https://repo.almalinux.org/almalinux/9/cloud/x86_64/images/CHECKSUM",
}, {
	Name: "amazonlinux-2023", Title: "Amazon Linux 2023 (KVM image)", Image: "amazonlinux:2023", User: "ec2-user", Arch: "amd64",
	URL:  "https://cdn.amazonlinux.com/al2023/os-images/latest/kvm/al2023-kvm-*-x86_64.xfs.gpt.qcow2",
	Sums: "https://cdn.amazonlinux.com/al2023/os-images/latest/kvm/SHA256SUMS",
}, {
	Name: "opensuse-leap-15.6", Title: "openSUSE Leap 15.6 (Minimal VM, Cloud)", Image: "opensuse/leap:15.6", User: "opensuse", EC2User: "ec2-user", Arch: "amd64",
	URL:  "https://download.opensuse.org/distribution/leap/15.6/appliances/openSUSE-Leap-15.6-Minimal-VM.x86_64-Cloud.qcow2",
	Sums: "https://download.opensuse.org/distribution/leap/15.6/appliances/openSUSE-Leap-15.6-Minimal-VM.x86_64-Cloud.qcow2.sha256",
}}

// FindSystem is the system that somebody asked for: by its name, or with "true"
// the one that the container image stands for.
func FindSystem(asked, image string) (System, bool) {
	i := slices.IndexFunc(Systems, func(s System) bool {
		return strings.EqualFold(s.Name, asked) || strings.EqualFold(asked, "true") && s.Image == image
	})
	if i < 0 {
		return System{}, false
	}
	return Systems[i], true
}

// ImageFor is the container image of an instance that says this of a virtual
// machine: of a system that it names, the one that stands for that.
func ImageFor(asked, image string) string {
	if s, ok := FindSystem(asked, image); ok {
		return s.Image
	}
	return image
}

// Asked is whether what an instance says of a virtual machine is a wish for one.
func Asked(value string) bool {
	return !slices.Contains([]string{"", "false", "no", "0"}, strings.ToLower(strings.TrimSpace(value)))
}

// Local is where a system's image is in a directory of them, or "". A newer one
// is beside the older, on which the disks of machines depend.
func (s System) Local(dir string) string {
	if dir == "" {
		return ""
	}
	all, _ := filepath.Glob(filepath.Join(dir, s.Name+"-"+s.Arch+"-*.img"))
	slices.SortFunc(all, func(a, b string) int { return cmp.Or(changed(b).Compare(changed(a)), cmp.Compare(a, b)) })
	if len(all) == 0 {
		return ""
	}
	return all[0]
}

func changed(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// WriteMachineImage writes what MachineImage is built from.
func WriteMachineImage(dir string) error {
	for _, name := range []string{"Dockerfile", "machine", "guest"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(machineFile(name)), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func machineFile(name string) string {
	b, _ := machineFiles.ReadFile("machine/" + name)
	return string(b)
}

func randomText() string { return rand.Text() }

// Login is somebody who may log in to a machine, with a key.
type Login struct{ User, Key string }

// host is what Docker's own machine is like: found out once, as it takes a
// container to ask.
type host struct {
	mu        sync.Mutex
	arch      string
	kvm, done bool
}

func (e *Engine) hostOf(ctx context.Context) (arch string, kvm bool, err error) {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	if e.host.done {
		return e.host.arch, e.host.kvm, nil
	}
	ask := docker.RunOptions{Name: e.cfg.NamePrefix + "-check-" + strings.ToLower(randomText()), Image: MachineImage, Entrypoint: "uname", Args: []string{"-m"}, Network: "none"}
	withKVM := ask
	withKVM.Devices = []string{"/dev/kvm"}
	out, err := e.docker.RunToEnd(ctx, withKVM)
	kvm = err == nil
	if !kvm {
		if out, err = e.docker.RunToEnd(ctx, ask); err != nil {
			return "", false, err
		}
	}
	e.host.arch, e.host.kvm, e.host.done = strings.TrimSpace(string(out)), kvm, true
	return e.host.arch, kvm, nil
}

// machineFor is the image of the system that an instance asks for, and else why
// it is to be a container.
func (e *Engine) machineFor(ctx context.Context, i *Instance) (sys System, image, why string) {
	sys, ok := FindSystem(i.Machine, i.Image)
	if !ok {
		wanted := i.Machine
		if strings.EqualFold(wanted, "true") {
			wanted = i.Image
		}
		return sys, "", fmt.Sprintf("there is no virtual machine of %s; nimbus vm list has those there are", wanted)
	}
	missing := "its system is not on this computer: nimbus vm get " + sys.Name
	if present, _ := e.docker.ImagePresent(ctx, MachineImage); !present {
		return sys, "", missing
	}
	arch, kvm, err := e.hostOf(ctx)
	if err != nil {
		log.Printf("nimbus: asking Docker whether it can run virtual machines: %v", err)
		return sys, "", "Docker did not run " + MachineImage + "; Nimbus's log says why"
	}
	sys, ok = sys.For(arch)
	if !ok {
		return sys, "", "Docker's machine is " + arch + ", as on a Mac with Apple silicon, and " + sys.Name + " is here for x86_64 only"
	}
	if image = sys.Local(e.cfg.Machines); image == "" {
		return sys, "", missing
	}
	i.emulated = !kvm
	return sys, image, ""
}

// asMachine makes a container's options those of a machine.
func (e *Engine) asMachine(ctx context.Context, i *Instance, sys System, image string, opts *docker.RunOptions) error {
	seccomp, err := e.seccompFile()
	if err != nil {
		return err
	}
	meta := map[string]any{"instance-id": i.ResourceID, "local-hostname": machineHostname(i.Name)}
	i.logins = e.loginsOf(i)
	m, _ := json.Marshal(meta)
	boot := machineFile("boot.sh")
	if i.StartupInMetadata {
		boot += "sh <<'NIMBUS'\n" + machineFile("startup") + "NIMBUS\n"
	}
	var env strings.Builder
	for k, v := range i.Env {
		if !strings.ContainsAny(v, "\"\n") {
			fmt.Fprintf(&env, "%s=\"%s\"\n", k, v)
		}
	}
	opts.Env = map[string]string{
		"NIMBUS_SEED_META":      pack(string(m) + "\n"),
		"NIMBUS_SEED_USER":      pack(i.CloudInit),
		"NIMBUS_SEED_HOOK":      pack(machineFile("hook")),
		"NIMBUS_SEED_BOOT":      pack(boot),
		"NIMBUS_SEED_LOGINS":    pack(i.logins),
		"NIMBUS_SEED_LOGINS_SH": pack(machineFile("logins")),
		"NIMBUS_SEED_ENV":       pack(env.String()),
		"NIMBUS_METADATA_NAME":  i.MetadataName,
		"NIMBUS_DOCKERS_ROUTE":  cloudnet.DockersRoute,
		"NIMBUS_PORTS":          machinePorts,
		envAwaitRoute:           opts.Env[envAwaitRoute],
	}
	if i.MetadataPort > 0 {
		opts.Env["NIMBUS_METADATA_PORT"] = strconv.Itoa(i.MetadataPort)
	}
	// The script from here and not the image's own, so that a Nimbus with another
	// one needs no other image, which would be a download.
	opts.Image, opts.Args = MachineImage, []string{"sh", "-c", machineFile("machine")}
	if i.RootGB > 0 {
		opts.Env["NIMBUS_DISK"] = strconv.Itoa(i.RootGB) + "G"
	}
	if e.keepsDisks() {
		opts.Env["NIMBUS_DISK_BUS"] = e.cfg.DiskBus
		table, err := e.layDisks(ctx, i, false)
		if err != nil {
			return fmt.Errorf("its disks: %w", err)
		}
		opts.Mounts = append(opts.Mounts, docker.Mount{Path: disksPath, Source: e.cfg.DiskVolume, Within: "at/" + DiskSerial(i.ResourceID)})
		opts.Env["NIMBUS_SEED_DISKS"] = pack(machineFile("name-disks"))
		if table != "" {
			i.namedDisks = &table
		}
	}
	opts.VolumesRO = map[string]string{image: "/system.img"}
	opts.CapDrop, opts.CapAdd = []string{"ALL"}, []string{"SETUID", "SETGID"}
	opts.SecurityOpt = []string{"no-new-privileges", "apparmor=unconfined", "seccomp=" + seccomp}
	opts.StopTimeout = machineStopTimeout
	if i.emulated {
		opts.Labels[docker.LabelEmulated] = "true"
	} else {
		opts.Devices = []string{"/dev/kvm"}
	}
	if opts.Memory > 0 {
		opts.Memory += machineOverhead
	}
	opts.Labels[docker.LabelMachine] = sys.Name
	return nil
}

// machineStarted is what the container prints as it hands over to QEMU.
const machineStarted = "nimbus: a virtual machine with"

// waitForMachine waits until QEMU runs, which is when a cloud calls an instance
// running: what boots in it is the instance's own affair.
func (e *Engine) waitForMachine(ctx context.Context, i *Instance) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for started := 0; started < 3; {
		if err := docker.Ended(ctx, e.docker, i.Container); err != nil {
			return err
		}
		if out, err := e.docker.Logs(ctx, i.Container, time.Time{}); err == nil && strings.Contains(string(out), machineStarted) {
			started++ // and is still there a moment later
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the virtual machine %s did not start: docker logs %s", i.Name, i.Container)
		case <-time.After(150 * time.Millisecond):
		}
	}
	return nil
}

// machineStopTimeout is how long a machine that is switched off has, before it is
// as if its plug were pulled.
const machineStopTimeout = 40 * time.Second

func machineHostname(name string) string {
	name = docker.SanitiseName(name)
	return name[:min(len(name), 60)]
}

// seccompFile is where docker's client can read the list of system calls.
func (e *Engine) seccompFile() (string, error) {
	want := []byte(machineFile("seccomp.json"))
	sum := sha256.Sum256(want)
	path := filepath.Join(e.cfg.Machines, "seccomp-"+hex.EncodeToString(sum[:6])+".json")
	// Of another list there is another file, and one is there whole or not at all:
	// Docker may be reading it for a machine that starts beside this one.
	seccompMu.Lock()
	defer seccompMu.Unlock()
	if had, err := os.ReadFile(path); err == nil && bytes.Equal(had, want) {
		return path, nil
	}
	if err := os.WriteFile(path+".new", want, 0o644); err != nil {
		return "", err
	}
	return path, os.Rename(path+".new", path)
}

// seccompMu is one for all engines: three clouds have one each, and one directory, and
// Windows replaces no file that another has open.
var seccompMu sync.Mutex

// inMachine is a command as docker runs it in an instance: in the machine, by
// its SSH server, where there is one.
func (i *Instance) command(cmd []string) []string {
	if i.System == "" {
		return cmd
	}
	return append([]string{"guest"}, cmd...)
}

// loginsOf is who may log in to a machine now, as the program in it reads that.
func (e *Engine) loginsOf(i *Instance) string {
	if e.cfg.Logins == nil {
		return ""
	}
	var b strings.Builder
	for _, l := range e.cfg.Logins(i.ResourceID) {
		if l.User != "" && l.User != "root" && !strings.ContainsAny(l.User+l.Key, "\r\n\t") {
			fmt.Fprintf(&b, "%s\t%s\n", l.User, l.Key)
		}
	}
	return b.String()
}

// syncLogins tells a machine who may log in to it, if that has changed since it
// was told: a key that is taken away in the cloud opens nothing from then on.
func (e *Engine) syncLogins(ctx context.Context, i *Instance) error {
	i.loginsMu.Lock()
	defer i.loginsMu.Unlock()
	want := e.loginsOf(i)
	if i.toldLogins && i.logins == want {
		return nil
	}
	var said strings.Builder
	code, err := e.docker.ExecStream(ctx, i.Container, strings.NewReader(want), io.Discard, &said,
		"sh", "-c", `{ printf 'root\t'; cat /machine/key.pub; cat; } | guest nimbus-logins`)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d: %s", code, strings.TrimSpace(said.String()))
	}
	if err != nil {
		return err
	}
	i.logins, i.toldLogins = want, true
	return nil
}

// relaySSH gives a connection to the machine's own SSH server, so that a client
// has everything that has: its terminal, scp and forwarding.
func (e *Engine) relaySSH(ln net.Listener, resourceID string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			i := e.Get(resourceID)
			if i == nil {
				return
			}
			if err := e.syncLogins(context.Background(), i); err != nil {
				log.Printf("nimbus: %s takes no login: it could not be told who may: %v", i.Name, err)
				return
			}
			_, _ = e.docker.ExecStream(context.Background(), i.Container, c, c, io.Discard,
				"sh", "-c", `exec nc "$(cat /run/machine/ip)" 22`)
		}()
	}
}

// watch tells the cloud when a machine has switched itself off, which no
// container of an instance ever does.
func (e *Engine) watch(i *Instance) {
	if i.System == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	if e.watching == nil {
		e.watching = map[string]context.CancelFunc{}
	}
	if had := e.watching[i.ResourceID]; had != nil {
		had()
	}
	e.watching[i.ResourceID] = cancel
	e.mu.Unlock()
	go func() { // which waits while it boots
		for ctx.Err() == nil {
			_ = e.syncLogins(ctx, i)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
	if e.keepsDisks() {
		go e.keepNamingDisks(ctx, i)
	}
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			c, err := e.docker.Inspect(ctx, i.Container)
			if err != nil || c.Running || c.Status != "exited" || ctx.Err() != nil {
				continue
			}
			if e.cfg.Off != nil {
				e.cfg.Off(i.ResourceID)
			}
			return
		}
	}()
}

func (e *Engine) unwatch(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if stop := e.watching[resourceID]; stop != nil {
		stop()
		delete(e.watching, resourceID)
	}
}

// MachineState is what an instance says of itself where a virtual machine was
// asked for. A client that did not ask sees nothing.
type MachineState struct {
	Kind   string `json:"kind"` // "virtual machine" or "container"
	System string `json:"system,omitempty"`
	Note   string `json:"note,omitempty"`
}

// State is that of an instance that Start has started, or nil.
func (e *Engine) State(i *Instance) *MachineState {
	switch {
	case i.System != "" && !i.emulated:
		return &MachineState{Kind: "virtual machine", System: i.System}
	case i.System != "":
		return &MachineState{Kind: "virtual machine", System: i.System, Note: "emulated, which is slow: Docker has no /dev/kvm here"}
	case i.WhyContainer != "":
		return &MachineState{Kind: "container", Note: "not the virtual machine that was asked for: " + i.WhyContainer}
	}
	return nil
}
