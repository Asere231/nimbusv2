package vm

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Data disks: EBS volumes, managed disks and persistent disks.
//
// Only a virtual machine has them, as a container has no block devices. Each is a
// file that grows with what is written to it, in one Docker volume of this cloud.
// A disk that is attached has a second name there, in a directory of its machine,
// and that directory is all that the machine's container is given: so a disk can be
// plugged into a machine that runs, outlives it, and is another machine's
// afterwards, and no machine can reach a disk that is not its own.
//
// Nothing is made before a disk is first attached. Until then it is only a size.

// Disk is one that an instance has now.
type Disk struct {
	ID       string // the caller's identifier
	GB       int
	ReadOnly bool
	// Links are what the disk is found by under /dev in the machine, as the
	// cloud's own images have it: "sdf", "disk/by-id/google-data".
	Links []string
}

const disksPath = "/disks"

// DiskSerial is the serial number a disk has in a machine, and its file's name.
func DiskSerial(id string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(id)))
	return "n" + hex.EncodeToString(sum[:9]) // a letter first and 20 at most, for QEMU
}

// keepsDisks is whether machines have disks here.
func (e *Engine) keepsDisks() bool { return e.cfg.DiskVolume != "" && !e.oldDocker.Load() }

// withoutDisks is for a machine that did not start. It makes its options those for a
// Docker that cannot mount a part of a volume, if this is one, and none is tried again.
//
// That is tried and not read from the error, which has the command in it, and so the
// name of the option whatever went wrong.
func (e *Engine) withoutDisks(ctx context.Context, i *Instance, opts *docker.RunOptions, err error) bool {
	at := slices.IndexFunc(opts.Mounts, func(m docker.Mount) bool { return m.Path == disksPath })
	if at < 0 {
		return false
	}
	runs := func(with ...docker.Mount) bool {
		_, err := e.docker.RunToEnd(ctx, docker.RunOptions{Name: e.cfg.NamePrefix + "-check-" + strings.ToLower(randomText()),
			Image: MachineImage, Entrypoint: "true", Network: "none", Mounts: with})
		return err == nil
	}
	if runs(opts.Mounts[at]) || !runs() {
		return false
	}
	e.oldDocker.Store(true)
	log.Printf("nimbus: this Docker is older than 26, so virtual machines have no data disks: %v", err)
	opts.Mounts = slices.DeleteFunc(opts.Mounts, func(m docker.Mount) bool { return m.Path == disksPath })
	delete(opts.Env, "NIMBUS_SEED_DISKS")
	i.laid, i.namedDisks = nil, nil
	return true
}

func (e *Engine) disksOf(resourceID string) []Disk {
	if e.cfg.Disks == nil || !e.keepsDisks() {
		return nil
	}
	return e.cfg.Disks(resourceID)
}

// diskTable is what the scripts read: serial, size, how, and the links.
func diskTable(disks []Disk) string {
	var b strings.Builder
	disks = slices.Clone(disks)
	slices.SortStableFunc(disks, func(a, b Disk) int { return cmp.Compare(DiskSerial(a.ID), DiskSerial(b.ID)) })
	for _, d := range disks {
		how := "rw"
		if d.ReadOnly {
			how = "ro"
		}
		fmt.Fprintf(&b, "%s %d %s", DiskSerial(d.ID), max(d.GB, 1), how)
		for _, l := range d.Links {
			if plainLink(l) {
				b.WriteString(" " + l)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// plainLink is whether a name may be made under /dev by a rule of the machine's:
// it is a client's text, and root in the machine reads it.
func plainLink(l string) bool {
	return l != "" && len(l) < 200 && !strings.Contains(l, "..") && !strings.HasPrefix(l, "/") &&
		strings.Trim(l, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/") == ""
}

// inDisks runs a script in a container that has the whole volume at /v. Docker makes
// the volume if it is not there. Whoever calls it holds volumeMu.
func (e *Engine) inDisks(ctx context.Context, script string, env map[string]string) (string, error) {
	e.mu.Lock()
	e.disksUsed = true
	e.mu.Unlock()
	out, err := e.docker.RunToEnd(ctx, docker.RunOptions{
		Name: e.cfg.NamePrefix + "-disks-" + strings.ToLower(randomText()), Image: MachineImage, Entrypoint: "/bin/sh",
		Args: []string{"-c", script}, Env: env, Network: "none", WorkDir: "/v",
		Volumes: map[string]string{e.cfg.DiskVolume: "/v"},
		Labels:  map[string]string{docker.LabelRole: "disks"},
	})
	return string(out), err
}

// layDisks makes a machine's directory what it should be: the disks it has now,
// each made if it never was and made larger if it has grown. known is that the engine
// knows the machine, which it does from its start to its delete.
func (e *Engine) layDisks(ctx context.Context, i *Instance, known bool) (table string, err error) {
	table = diskTable(e.disksOf(i.ResourceID))
	i.laid = nil
	e.volumeMu.RLock()
	defer e.volumeMu.RUnlock()
	// One that runs is registered, and a delete takes that away before it takes its
	// place among the disks away: so this gives none to a machine that is gone.
	if known && e.Get(i.ResourceID) != i {
		return table, errors.New("the machine is gone")
	}
	_, err = e.inDisks(ctx, machineFile("lay-disks"), map[string]string{
		"NIMBUS_DISKS": pack(table), "NIMBUS_AT": DiskSerial(i.ResourceID)})
	if err == nil {
		i.laid = &table
	}
	return table, err
}

// madeWithoutDisks is how plug-disks ends in a machine of a Nimbus that had none.
const madeWithoutDisks = 3

// SettleDisks gives a machine the disks that the cloud says it has now, whether it
// runs or not. For an instance that is no machine, or is not known, there is
// nothing to do.
func (e *Engine) SettleDisks(ctx context.Context, resourceID string) error {
	i := e.Get(resourceID)
	if i == nil || i.System == "" || !e.keepsDisks() {
		return nil
	}
	i.disksMu.Lock()
	defer i.disksMu.Unlock()
	if i.laid != nil && *i.laid == diskTable(e.disksOf(resourceID)) {
		return nil // it has them
	}
	if _, err := e.layDisks(ctx, i, true); err != nil {
		return fmt.Errorf("the disks of %s: %w", i.Name, err)
	}
	c, err := e.docker.Inspect(ctx, i.Container)
	if err != nil {
		return err
	}
	if !c.Running {
		return nil // it finds them when it boots
	}
	var said strings.Builder
	code, err := e.docker.ExecStream(ctx, i.Container, strings.NewReader(""), io.Discard, &said, "sh", "-c", machineFile("plug-disks"))
	if err == nil && code == madeWithoutDisks && *i.laid == "" {
		return nil // and it needs none
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d: %s", code, strings.TrimSpace(said.String()))
	}
	if err != nil {
		i.laid = nil // it may have some of them
		return fmt.Errorf("the disks of %s: %w", i.Name, err)
	}
	return nil
}

// nameDisks tells a machine what its disks are called, if that has changed since
// it was told. It waits while the machine boots.
func (e *Engine) nameDisks(ctx context.Context, i *Instance) error {
	table := diskTable(e.disksOf(i.ResourceID))
	i.disksMu.Lock()
	named := i.namedDisks
	i.disksMu.Unlock()
	if named == nil && table == "" || named != nil && *named == table {
		return nil
	}
	// Whoever is in the machine can make this wait, so nothing is held meanwhile.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := e.docker.ExecStream(ctx, i.Container, strings.NewReader(table), io.Discard, io.Discard, append([]string{"guest", "sh", "-c"}, machineFile("name-disks"))...)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d", code)
	}
	if err == nil {
		i.disksMu.Lock()
		i.namedDisks = &table
		i.disksMu.Unlock()
	}
	return err
}

// tidyVolume is the end of each script that takes something out of the volume. It says
// when nothing is left: no disk, and no machine's directory, which each machine has. A
// file being made is of a container that was killed, as nothing else is at work here.
const tidyVolume = `
rm -f all/*.new
rmdir all at 2>/dev/null
[ -n "$(ls -A)" ] || echo empty`

// takeOut runs a script that takes something out of the volume, and removes the volume
// with the last of it. With no volume there is nothing to take out, and running
// anything would make one: until 2026-12-31 that is what a delete of a disk that no
// machine ever had did, and an empty volume stayed for each cloud.
func (e *Engine) takeOut(ctx context.Context, script string, env map[string]string) error {
	if e.cfg.DiskVolume == "" {
		return nil
	}
	// Alone: a machine that is being made has its directory before it has a container.
	e.volumeMu.Lock()
	defer e.volumeMu.Unlock()
	return e.takeOutLocked(ctx, script, env)
}

func (e *Engine) takeOutLocked(ctx context.Context, script string, env map[string]string) error {
	// Its time begins now: many deletes at once wait for each other here, and one that
	// gave up would leave what was on its disk for good.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if there, err := e.docker.VolumePresent(ctx, e.cfg.DiskVolume); err != nil || !there {
		return err
	}
	if there, err := e.docker.ImagePresent(ctx, MachineImage); err != nil {
		return err
	} else if !there {
		return fmt.Errorf("the image %s, which can read %s, is not here any more", MachineImage, e.cfg.DiskVolume)
	}
	out, err := e.inDisks(ctx, script+tidyVolume, env)
	if err != nil || strings.TrimSpace(out) != "empty" {
		return err
	}
	return e.docker.RemoveVolume(ctx, e.cfg.DiskVolume)
}

// DeleteDisk removes what was written to disks that nobody has any more. With Docker
// down that is done when it answers.
func (e *Engine) DeleteDisk(ctx context.Context, ids ...string) error {
	serials := make([]string, len(ids))
	for i, id := range ids {
		serials[i] = DiskSerial(id)
	}
	err := e.takeOut(ctx, `for d in $NIMBUS_DISK; do rm -f all/"$d".qcow2 at/*/"$d".qcow2; done`, map[string]string{"NIMBUS_DISK": strings.Join(serials, " ")})
	if errors.Is(err, docker.ErrUnavailable) {
		for _, id := range ids {
			docker.OweRedo(e.docker, id, docker.RedoDisk)
		}
	}
	return err
}

// dropDisks forgets a machine that is gone. Its disks stay.
func (e *Engine) dropDisks(ctx context.Context, resourceID string) error {
	return e.takeOut(ctx, dropMachine, map[string]string{"NIMBUS_AT": DiskSerial(resourceID)})
}

const dropMachine = `rm -rf at/"$NIMBUS_AT"`

// dropFailed is dropDisks for a machine that did not start, whose time may be up.
func (e *Engine) dropFailed(i *Instance) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.dropDisks(ctx, i.ResourceID); err != nil {
		log.Printf("nimbus: %s did not start, and its list of disks is left: %v", i.Name, err)
	}
}

// RedoDisks does what Docker, being down, kept a delete from doing: see
// docker.IsDiskRedo. A cloud calls it from its own OnRedo.
func (e *Engine) RedoDisks(ctx context.Context, id, what string) error {
	if what == docker.RedoDisk {
		return e.DeleteDisk(ctx, id)
	}
	if e.cfg.DiskVolume == "" {
		return nil
	}
	e.volumeMu.Lock()
	defer e.volumeMu.Unlock()
	e.mu.Lock()
	starting, there := e.starting > 0, e.inst[id] != nil
	e.mu.Unlock()
	switch {
	case there:
		return nil // one of that name was made since, and this is its
	case starting:
		return errors.New("a machine is starting, and may be that one")
	}
	return e.takeOutLocked(ctx, dropMachine, map[string]string{"NIMBUS_AT": DiskSerial(id)})
}

// removeDisks is for a Nimbus that keeps nothing.
func (e *Engine) removeDisks(ctx context.Context) {
	e.volumeMu.Lock()
	defer e.volumeMu.Unlock()
	e.mu.Lock()
	used := e.disksUsed
	e.mu.Unlock()
	if used && !e.cfg.KeepRunning {
		if err := e.docker.RemoveVolume(ctx, e.cfg.DiskVolume); err != nil {
			log.Printf("nimbus: removing %s: %v", e.cfg.DiskVolume, err)
		}
	}
}

// keepNamingDisks does so at once and whenever the names change.
func (e *Engine) keepNamingDisks(ctx context.Context, i *Instance) {
	for ctx.Err() == nil {
		_ = e.nameDisks(ctx, i)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

// diskState are the fields of an Instance that this file has.
type diskState struct {
	disksMu    sync.Mutex
	laid       *string // the table that it has the disks of; nil is not known
	namedDisks *string // what the machine was told of names; nil is nothing yet
}

// DiskNote is what there is to say of a disk that is attached to an instance:
// nothing for a machine, which has it, and that it is on record only for what is a
// container.
func (e *Engine) DiskNote(resourceID string) string {
	i := e.Get(resourceID)
	switch {
	case i == nil:
		return ""
	case i.System == "":
		return "attached in name only: " + i.Name + " is a container, which has no block devices, and not a virtual machine"
	case e.oldDocker.Load():
		return "attached in name only: real disks need Docker 26 or newer"
	case !e.keepsDisks():
		return "attached in name only: this Nimbus keeps no disks"
	}
	return ""
}

// DiskVolumeName is the Docker volume for the disks of one cloud's server: the same
// at each start for one that keeps its data in a directory, and new for one that
// keeps nothing.
func DiskVolumeName(prefix, dataDir, more string) string {
	from := dataDir
	if from == "" {
		from = randomText()
	}
	return prefix + "-disks-" + DiskSerial(from + "|" + more)[1:13]
}
