package docker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fast is a list that asks often.
func fast(path string) *Leftovers {
	l := NewLeftovers(path)
	l.poll, l.rest = 5*time.Millisecond, 20*time.Millisecond
	return l
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

func runFor(t *testing.T, c Client, name, resource string) {
	t.Helper()
	if _, err := c.Run(context.Background(), RunOptions{Name: name, Image: "i", Labels: map[string]string{LabelResource: resource}}); err != nil {
		t.Fatal(err)
	}
}

func names(f *Fake) string {
	var out []string
	for _, c := range f.Containers() {
		out = append(out, strings.TrimPrefix(c.Name, "/"))
	}
	return strings.Join(out, " ")
}

func TestWhatDockerDidNotRemoveIsRemovedWhenItAnswers(t *testing.T) {
	f := NewFake()
	l := fast("")
	told := make(chan string, 10)
	l.Tell = func(cloud, resource, note string, gone bool) {
		if gone {
			told <- cloud + " " + resource + " " + note
		}
	}
	c := l.Client(f, "azure")
	runFor(t, c, "app", "/x/App")
	runFor(t, c, "side", "/x/App")
	runFor(t, c, "other", "/x/App-two")
	runFor(t, c, "run-1", "/x/job/executions/1")
	runFor(t, c, "named", "")
	_ = c.EnsureNetwork(context.Background(), "net")

	f.SetUnavailable(true)
	Owe(c, "/x/app") // ids are matched without case
	OweUnder(c, "/x/job/executions/")
	if err := c.Remove(context.Background(), "named"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Remove = %v, want the error passed on", err)
	}
	_ = c.RemoveNetwork(context.Background(), "net")
	time.Sleep(30 * time.Millisecond)
	if n := len(l.Owed()); n != 4 {
		t.Fatalf("%d things are owed while Docker is down, want 4: %+v", n, l.Owed())
	}
	f.SetUnavailable(false)
	eventually(t, "nothing is owed", func() bool { return len(l.Owed()) == 0 })
	if got := names(f); got != "other" {
		t.Errorf("containers left: %q, want only the other resource's", got)
	}
	if len(f.Networks()) != 0 {
		t.Error("the network is still there")
	}
	if got := <-told; !strings.HasPrefix(got, "azure /x/app ") || !strings.Contains(got, "removed: 2") {
		t.Errorf("told %q", got)
	}
}

// A resource made again must not lose its new container to the old one's
// delete, nor find the old one there.
func TestWhatIsMadeAgainIsNotTakenForWhatWasLeft(t *testing.T) {
	f := NewFake()
	l := NewLeftovers("")
	c := l.Client(f, "aws")
	runFor(t, c, "old", "r")
	f.SetUnavailable(true)
	Owe(c, "r")
	_ = c.Remove(context.Background(), "new")
	f.SetUnavailable(false)
	runFor(t, c, "new", "r") // before the poll has come round
	if got := names(f); got != "new" {
		t.Fatalf("containers: %q, want the new one alone", got)
	}
	if n := len(l.Owed()); n != 0 {
		t.Errorf("%d still owed", n)
	}
	// Even when Docker refuses to remove the old one for now.
	runFor(t, c, "old", "r")
	f.SetUnavailable(true)
	Owe(c, "r")
	_ = c.Remove(context.Background(), "newer")
	f.SetUnavailable(false)
	f.FailRemove("old", errors.New("removal is already in progress"))
	runFor(t, c, "newer", "r")
	f.FailRemove("old", nil)
	if err := c.Available(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := names(f); got != "newer" {
		t.Errorf("containers: %q, want the newer one alone", got)
	}
}

func TestWhatIsOwedSurvivesAStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "docker-leftovers.json")
	f := NewFake()
	c := NewLeftovers(path).Client(f, "gcp")
	runFor(t, c, "a", "r")
	f.SetUnavailable(true)
	Owe(c, "r")

	next := fast(path)
	if owed := next.Owed(); len(owed) != 1 || owed[0].Name != "r" || owed[0].Cloud != "gcp" {
		t.Fatalf("read back %+v", owed)
	}
	next.Client(f, "gcp")
	f.SetUnavailable(false)
	eventually(t, "the container goes", func() bool { return names(f) == "" })
	eventually(t, "the file goes", func() bool { _, err := os.Stat(path); return os.IsNotExist(err) })
}

func TestAFileThatCannotBeReadIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	if err := os.WriteFile(path, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := len(NewLeftovers(path).Owed()); n != 0 {
		t.Errorf("%d owed", n)
	}
	if _, err := os.Stat(path + ".unreadable"); err != nil {
		t.Error(err)
	}
	// An entry with no name would match nothing, or everything.
	if err := os.WriteFile(path, []byte(`[{"kind":"under","name":""},null]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := len(NewLeftovers(path).Owed()); n != 0 {
		t.Errorf("%d owed from entries with no name", n)
	}
}

// A start that Docker did not answer either must not lose what is owed.
func TestAFailedRunKeepsWhatIsOwed(t *testing.T) {
	f := NewFake()
	l := NewLeftovers("")
	c := l.Client(f, "aws")
	ctx := context.Background()
	runFor(t, c, "a", "")
	f.SetUnavailable(true)
	_, _, _ = c.Remove(ctx, "a"), c.RemoveNetwork(ctx, "n"), c.RemoveImage(ctx, "i")
	_ = c.RemoveVolume(ctx, "v")
	_, _ = c.Run(ctx, RunOptions{Name: "a", Image: "i", Volumes: map[string]string{"v": "/v"}})
	_, _ = c.EnsureNetwork(ctx, "n"), c.Build(ctx, ".", "i")
	if n := len(l.Owed()); n != 4 {
		t.Errorf("%d owed, want all 4: %+v", n, l.Owed())
	}
	f.SetUnavailable(false)
	runFor(t, c, "a", "")
	if n := len(l.Owed()); n != 0 || names(f) != "a" {
		t.Errorf("%d owed, containers %q", n, names(f))
	}
}

// Docker answers and says no: a container is asked about again, and an image
// or a volume that something else uses is let be.
func TestWhatDockerRefusesToRemove(t *testing.T) {
	f := NewFake()
	l := fast("")
	c := l.Client(f, "aws")
	runFor(t, c, "stuck", "r")
	f.FailRemove("stuck", errors.New("device or resource busy"))
	if c.Remove(context.Background(), "stuck") == nil {
		t.Fatal("no error")
	}
	time.Sleep(40 * time.Millisecond)
	if len(l.Owed()) != 1 {
		t.Fatalf("owed: %+v", l.Owed())
	}
	f.FailRemove("stuck", nil)
	eventually(t, "it goes", func() bool { return names(f) == "" && len(l.Owed()) == 0 })

	if _, err := c.Run(context.Background(), RunOptions{Name: "user", Image: "i", Volumes: map[string]string{"vol": "/v"}}); err != nil {
		t.Fatal(err)
	}
	if c.RemoveVolume(context.Background(), "vol") == nil {
		t.Fatal("a volume in use was removed")
	}
	if len(l.Owed()) != 0 {
		t.Errorf("a volume in use is owed: %+v", l.Owed())
	}
	f.SetUnavailable(true)
	_ = c.RemoveVolume(context.Background(), "vol")
	f.SetUnavailable(false)
	eventually(t, "it is let be", func() bool { return len(l.Owed()) == 0 })
}

func TestWorkOfACloudsOwnIsDoneAgain(t *testing.T) {
	f := NewFake()
	l := fast("")
	c := l.Client(f, "azure")
	tries := make(chan string, 10)
	fail := errors.New("not yet")
	l.OnRedo("azure", func(ctx context.Context, resource, what string) error {
		_ = c.Available(ctx) // uses Docker, as a scale does
		err := fail
		fail = nil
		tries <- resource + " " + what
		return err
	})
	f.SetUnavailable(true)
	OweRedo(c, "cluster", "scale")
	time.Sleep(20 * time.Millisecond)
	if len(tries) != 0 {
		t.Fatal("done with Docker down")
	}
	f.SetUnavailable(false)
	eventually(t, "it is done", func() bool { return len(l.Owed()) == 0 })
	if len(tries) != 2 || <-tries != "cluster scale" {
		t.Errorf("%d tries", len(tries))
	}
}

// A volume that was to go, and that a container which runs to its end makes again: it
// goes before that, and not when the next container is run.
func TestAnOwedVolumeIsNotTakenAfterItWasMadeAgain(t *testing.T) {
	f := NewFakeFor(t)
	c := NewLeftovers("").Client(f, "aws")
	ctx := context.Background()
	f.SetUnavailable(true)
	_ = c.RemoveVolume(ctx, "vol")
	f.SetUnavailable(false)
	if _, err := c.RunToEnd(ctx, RunOptions{Name: "fills", Image: "x", Volumes: map[string]string{"vol": "/v"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(ctx, RunOptions{Name: "other", Image: "x"}); err != nil {
		t.Fatal(err)
	}
	if there, _ := c.VolumePresent(ctx, "vol"); !there {
		t.Error("what was put in it is gone")
	}
}
