package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a delete could not remove, remembered until it can.
//
// A delete goes ahead when Docker does not answer: a resource that failed
// BECAUSE Docker was down could not be deleted otherwise, and a `terraform
// destroy` would hang. Until 2026-12-26 that was all, so the record went and
// its container ran on with nothing that knew of it. Measured that day with
// Docker cut off: 13 kinds of resource on three clouds, all 13 the same.
//
// So the client the engines are given writes down whatever Docker did not
// remove, and removes it when Docker answers again: by itself, and in any case
// before it lists or runs anything, so that a new resource of the same name
// never meets the old one's containers. The list is a file in --home, with
// --persist and without it, because a Nimbus stopped while Docker is down
// forgets its containers too.

// Debt is one thing that is still to be done in Docker.
type Debt struct {
	Kind string `json:"kind"`
	// Name is a resource's id for the first three kinds, and Docker's own name
	// for the others.
	Name string `json:"name"`
	// What is only for owedRedo, and means something to its cloud alone.
	What  string    `json:"what,omitempty"`
	Cloud string    `json:"cloud,omitempty"`
	Since time.Time `json:"since"`
	// Asked is that Docker has said which containers a resource left. From then
	// on it is about those, whatever starts for the resource afterwards.
	Asked bool     `json:"asked,omitempty"`
	IDs   []string `json:"ids,omitempty"`

	removed int
	rest    time.Time // the poll leaves it alone until then
}

const (
	owedResource  = "resource" // every container labelled with the id
	owedUnder     = "under"    // the same, for every id that begins with it
	owedRedo      = "redo"     // work of the cloud's own, see OnRedo
	owedContainer = "container"
	owedNetwork   = "network"
	owedVolume    = "volume"
	owedImage     = "image"
)

func (d *Debt) key() string { return d.Kind + "\n" + strings.ToLower(d.Name) + "\n" + d.What }

func (d *Debt) covers(resource string) bool {
	return strings.EqualFold(resource, d.Name) ||
		d.Kind == owedUnder && strings.HasPrefix(strings.ToLower(resource), strings.ToLower(d.Name))
}

// Leftovers is the list. Use NewLeftovers.
type Leftovers struct {
	// Tell is given what a person should know: that something of a resource is
	// still there, and that it is gone. Nil writes to the log. Set it before
	// anything runs.
	Tell func(cloud, resource, note string, gone bool)

	// How often Docker is asked again while something is owed, and how long the
	// poll leaves something alone that failed though Docker answered.
	poll, rest time.Duration

	path string
	work sync.Mutex // held by whoever is removing

	mu      sync.Mutex
	inner   Client
	debts   map[string]*Debt // replaced and never changed, so a holder can tell whether its debt is still the same
	redo    map[string]func(ctx context.Context, resource, what string) error
	polling bool
}

// NewLeftovers reads the list from a file, or keeps it in memory for "".
func NewLeftovers(path string) *Leftovers {
	l := &Leftovers{poll: 3 * time.Second, rest: 30 * time.Second, path: path, debts: map[string]*Debt{},
		redo: map[string]func(context.Context, string, string) error{}}
	if path == "" {
		return l
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("nimbus: what is left in Docker cannot be read: %v", err)
		}
		return l
	}
	var saved []*Debt
	if err := json.Unmarshal(raw, &saved); err != nil {
		log.Printf("nimbus: %s cannot be read, so containers it names may be left in Docker; it is kept as %s.unreadable: %v", path, path, err)
		_ = os.Rename(path, path+".unreadable")
		return l
	}
	for _, d := range saved {
		if d != nil && d.Name != "" { // an empty one would be everybody's
			l.debts[d.key()] = d
		}
	}
	return l
}

// Client is c for one cloud: it writes down what is not removed, and removes
// what is owed as soon as Docker answers.
func (l *Leftovers) Client(c Client, cloud string) Client {
	c = Unwrap(c)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inner = c
	l.pollLocked()
	return &owing{Client: c, l: l, cloud: cloud}
}

// OnRedo says what a cloud does about an OweRedo. It returns nil only when it
// is done, or when there is nothing left to do it to; after an error it is
// asked again.
func (l *Leftovers) OnRedo(cloud string, f func(ctx context.Context, resource, what string) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.redo[cloud] = f
}

// Owed is everything that is still to be done.
func (l *Leftovers) Owed() []Debt {
	var out []Debt
	for _, d := range l.all() {
		out = append(out, *d)
	}
	return out
}

func (l *Leftovers) all() []*Debt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sortedLocked()
}

// sortedLocked has resources first: they are the ones whose containers are
// counted, and a network or a volume is in use until those are gone.
func (l *Leftovers) sortedLocked() []*Debt {
	order := []string{owedResource, owedUnder, owedContainer, owedNetwork, owedVolume, owedImage, owedRedo}
	out := make([]*Debt, 0, len(l.debts))
	for _, d := range l.debts {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *Debt) int {
		if n := slices.Index(order, a.Kind) - slices.Index(order, b.Kind); n != 0 {
			return n
		}
		return strings.Compare(a.key(), b.key())
	})
	return out
}

func (l *Leftovers) owe(d *Debt) {
	if d.Name == "" {
		return
	}
	d.Since = time.Now().UTC()
	l.mu.Lock()
	had := l.debts[d.key()]
	if had != nil {
		d.Since, d.IDs, d.removed = had.Since, had.IDs, had.removed
	}
	l.debts[d.key()] = d
	if had == nil {
		l.saveLocked()
	}
	l.pollLocked()
	l.mu.Unlock()
	if had != nil {
		return
	}
	switch d.Kind {
	case owedResource, owedUnder:
		l.tell(d, "deleted, but Docker did not answer, so anything it ran is still there. Nimbus removes it when Docker answers", false)
	case owedRedo:
		l.tell(d, "Docker did not answer, so the cluster still has what was deleted from it. Nimbus takes it out when Docker answers", false)
	}
}

func (l *Leftovers) tell(d *Debt, note string, gone bool) {
	if d.Kind == owedRedo && IsDiskRedo(d.What) {
		return // no cluster, and not a resource that anybody can look at
	}
	log.Printf("nimbus: %s: %s", d.Name, note)
	if l.Tell != nil {
		l.Tell(d.Cloud, d.Name, note, gone)
	}
}

// saveLocked writes the file whole and then puts it in place.
func (l *Leftovers) saveLocked() {
	if l.path == "" {
		return
	}
	err := func() error {
		if len(l.debts) == 0 {
			if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		raw, err := json.MarshalIndent(l.sortedLocked(), "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(l.path+".tmp", raw, 0o600); err != nil {
			return err
		}
		return os.Rename(l.path+".tmp", l.path)
	}()
	if err != nil {
		log.Printf("nimbus: what is left in Docker could not be written down: %v", err)
	}
}

// replace puts d in the place of was, or takes was off the list for nil. It
// does neither when the same has been owed again meanwhile.
func (l *Leftovers) replace(was, d *Debt) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.debts[was.key()] != was {
		return false
	}
	if d == nil {
		delete(l.debts, was.key())
	} else {
		l.debts[was.key()] = d
	}
	l.saveLocked()
	return true
}

// making takes a name off the list that is about to be given to something new.
// What it returns puts it back, for when Docker did not answer that either.
func (l *Leftovers) making(kind, name string) (undo func(error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := (&Debt{Kind: kind, Name: name}).key()
	was := l.debts[key]
	if was == nil {
		return func(error) {}
	}
	delete(l.debts, key)
	l.saveLocked()
	return func(err error) {
		if errors.Is(err, ErrUnavailable) {
			l.owe(&Debt{Kind: kind, Name: name, Cloud: was.Cloud})
		}
	}
}

// pollLocked asks Docker again every so often for as long as something is owed.
func (l *Leftovers) pollLocked() {
	if l.polling || l.inner == nil || len(l.debts) == 0 {
		return
	}
	l.polling = true
	go func() {
		for {
			time.Sleep(l.pause())
			l.mu.Lock()
			docker := l.inner
			if len(l.debts) == 0 {
				l.polling = false
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
			if docker.Available(context.Background()) == nil {
				l.settle(true)
				l.redoAll()
			}
		}
	}()
}

// pause is how long the poll waits: longer when all that is owed is resting.
func (l *Leftovers) pause() time.Duration {
	for _, d := range l.all() {
		if !time.Now().Before(d.rest) {
			return l.poll
		}
	}
	return max(l.poll, l.rest/3)
}

// settle removes what is owed. When Docker does not answer it leaves the rest
// for the next time. Only the poll lets a debt rest: whoever is about to make
// something must not find what is owed still there.
func (l *Leftovers) settle(poll bool) {
	if len(l.all()) == 0 {
		return
	}
	l.work.Lock()
	defer l.work.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l.mu.Lock()
	docker := l.inner
	l.mu.Unlock()
	if !l.ask(ctx, docker) {
		return
	}
	for _, d := range l.all() {
		if d.Kind == owedRedo || poll && time.Now().Before(d.rest) {
			continue
		}
		if !l.remove(ctx, docker, d) {
			return
		}
	}
}

// ask finds out which containers the resources left, and writes that down
// before any is removed. False is that Docker did not answer.
func (l *Leftovers) ask(ctx context.Context, docker Client) bool {
	var there []Container
	listed := false
	for _, was := range l.all() {
		if was.Asked || was.Kind != owedResource && was.Kind != owedUnder {
			continue
		}
		if !listed {
			var err error
			if there, err = docker.List(ctx, LabelResource); err != nil {
				return false
			}
			listed = true
		}
		d := *was
		d.Asked, d.IDs = true, slices.Clone(was.IDs)
		for _, c := range there {
			id := c.ID
			if id == "" {
				id = c.Name
			}
			if d.covers(c.Labels[LabelResource]) && !slices.Contains(d.IDs, id) {
				d.IDs = append(d.IDs, id)
			}
		}
		l.replace(was, &d)
	}
	return true
}

// remove does one debt. False is that Docker did not answer.
func (l *Leftovers) remove(ctx context.Context, docker Client, was *Debt) bool {
	var err error
	d := *was
	switch d.Kind {
	case owedResource, owedUnder:
		if !d.Asked {
			return true // owed again since ask
		}
		d.IDs = nil
		for _, id := range was.IDs {
			if e := docker.Remove(ctx, id); e != nil {
				err = e
				d.IDs = append(d.IDs, id)
			} else {
				d.removed++
			}
		}
	case owedContainer:
		err = docker.Remove(ctx, d.Name)
	case owedNetwork:
		err = docker.RemoveNetwork(ctx, d.Name)
	case owedVolume:
		err = docker.RemoveVolume(ctx, d.Name)
	case owedImage:
		err = docker.RemoveImage(ctx, d.Name)
	}
	switch {
	case errors.Is(err, ErrUnavailable):
		return false
	case err == nil:
		if l.replace(was, nil) && (d.Kind == owedResource || d.Kind == owedUnder) {
			l.tell(&d, fmt.Sprintf("Docker answers again, and what it ran is gone (containers removed: %d)", d.removed), true)
		}
	case d.Kind == owedNetwork || d.Kind == owedVolume || d.Kind == owedImage:
		// In use by something else, which an ordinary delete lets be as well.
		log.Printf("nimbus: Docker keeps the %s %s: %v", d.Kind, d.Name, err)
		l.replace(was, nil)
	default:
		if d.rest.IsZero() {
			log.Printf("nimbus: Docker does not remove what %s left, and is asked again: %v", d.Name, err)
		}
		d.rest = time.Now().Add(l.rest)
		l.replace(was, &d)
	}
	return true
}

// redoAll is for the poll alone: a cloud's own work uses the client, so it must
// not be done by somebody who is using it.
func (l *Leftovers) redoAll() {
	for _, was := range l.all() {
		l.mu.Lock()
		f := l.redo[was.Cloud]
		l.mu.Unlock()
		if was.Kind != owedRedo || f == nil || time.Now().Before(was.rest) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		err := f(ctx, was.Name, was.What)
		cancel()
		if err == nil {
			if l.replace(was, nil) {
				l.tell(was, "Docker answers again, and the cluster no longer has what was deleted from it", true)
			}
			continue
		}
		if was.rest.IsZero() {
			log.Printf("nimbus: %s still has what was deleted from it, and is asked again: %v", was.Name, err)
		}
		d := *was
		d.rest = time.Now().Add(l.rest)
		l.replace(was, &d)
	}
}

// Owe says that Docker could not be asked what a resource runs, which has to go.
func Owe(c Client, resource string) { owe(c, &Debt{Kind: owedResource, Name: resource}) }

// OweUnder is Owe for every resource whose id begins with prefix.
func OweUnder(c Client, prefix string) { owe(c, &Debt{Kind: owedUnder, Name: prefix}) }

// OweRedo says that a cloud has work of its own to do again. See OnRedo.
func OweRedo(c Client, resource, what string) {
	owe(c, &Debt{Kind: owedRedo, Name: resource, What: what})
}

func owe(c Client, d *Debt) {
	if o, ok := c.(*owing); ok {
		d.Cloud = o.cloud
		o.l.owe(d)
	}
}

// What is owed of the disks of virtual machines: what was on one, and the place a
// machine had among them. The engine of the machines does both, for every cloud.
const (
	RedoDisk         = "disk"
	RedoMachineDisks = "machine's disks"
)

// IsDiskRedo is whether an OweRedo is one of those two.
func IsDiskRedo(what string) bool { return what == RedoDisk || what == RedoMachineDisks }

// Down reports whether err, from work that used Docker, is that Docker does not
// answer. Work inside a container fails in words of its own, so it asks.
func Down(ctx context.Context, c Client, err error) bool {
	return err != nil && (errors.Is(err, ErrUnavailable) || c.Available(context.WithoutCancel(ctx)) != nil)
}

// Unwrap is the client that Leftovers.Client was given.
func Unwrap(c Client) Client {
	if o, ok := c.(*owing); ok {
		return o.Client
	}
	return c
}

// owing is the Client that Leftovers.Client makes.
type owing struct {
	Client
	l     *Leftovers
	cloud string
}

func (o *owing) Available(ctx context.Context) error {
	err := o.Client.Available(ctx)
	if err == nil {
		o.l.settle(false)
	}
	return err
}

func (o *owing) List(ctx context.Context, label string) ([]Container, error) {
	o.l.settle(false)
	return o.Client.List(ctx, label)
}

func (o *owing) Run(ctx context.Context, opts RunOptions) (string, error) {
	undo := o.running(opts)
	id, err := o.Client.Run(ctx, opts)
	undo(err)
	return id, err
}

func (o *owing) RunToEnd(ctx context.Context, opts RunOptions) ([]byte, error) {
	undo := o.running(opts)
	out, err := o.Client.RunToEnd(ctx, opts)
	undo(err)
	return out, err
}

// running is making for a container and for the volumes that Docker makes with it.
func (o *owing) running(opts RunOptions) (undo func(error)) {
	o.l.settle(false)
	all := []func(error){o.l.making(owedContainer, opts.Name)}
	for source := range opts.Volumes {
		all = append(all, o.l.making(owedVolume, source))
	}
	return func(err error) {
		for _, f := range all {
			f(err)
		}
	}
}

func (o *owing) Build(ctx context.Context, dir, tag string) error {
	o.l.settle(false)
	undo := o.l.making(owedImage, tag)
	err := o.Client.Build(ctx, dir, tag)
	undo(err)
	return err
}

func (o *owing) EnsureNetwork(ctx context.Context, name string) error {
	o.l.settle(false)
	undo := o.l.making(owedNetwork, name)
	err := o.Client.EnsureNetwork(ctx, name)
	undo(err)
	return err
}

// Remove owes a container whatever the reason it is still there. The three
// below it owe only for a Docker that did not answer: Docker refusing one that
// something else uses is an answer.
func (o *owing) Remove(ctx context.Context, name string) error {
	return o.unless(o.Client.Remove(ctx, name), owedContainer, name)
}

func (o *owing) RemoveNetwork(ctx context.Context, name string) error {
	return o.unless(o.Client.RemoveNetwork(ctx, name), owedNetwork, name)
}

func (o *owing) RemoveVolume(ctx context.Context, name string) error {
	return o.unless(o.Client.RemoveVolume(ctx, name), owedVolume, name)
}

func (o *owing) RemoveImage(ctx context.Context, tag string) error {
	return o.unless(o.Client.RemoveImage(ctx, tag), owedImage, tag)
}

func (o *owing) unless(err error, kind, name string) error {
	if err != nil && (kind == owedContainer || errors.Is(err, ErrUnavailable)) {
		owe(o, &Debt{Kind: kind, Name: name})
	}
	return err
}
