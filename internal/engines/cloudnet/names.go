package cloudnet

import (
	"context"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Names. In a cloud an instance finds the others of its network by name, from the
// cloud's own name server. Here the names are in its hosts file, which every program
// asks first. A name server of Nimbus's would have to send on what it does not know,
// to one outside, and Nimbus asks nothing outside this computer.
//
// So a program that asks a name server itself, as dig does, does not find them, and
// an instance's root may change them, for that instance alone.
//
// They are written from inside, as the instance's own root, and not by the container
// that has NET_ADMIN. They come before the routes, for which a boot script waits.

// hostname is what may be written in a hosts file. What a client chose is in it.
var hostname = regexp.MustCompile(`^[a-z0-9_]([a-z0-9._-]{0,251}[a-z0-9_])?$`)

// reserved are the names that mean something else in every instance.
func reserved(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".docker.internal") ||
		strings.HasPrefix(name, "metadata.goog")
}

// hostLines is the part of a hosts file that is ours.
func hostLines(names map[string][]string) string {
	var lines []string
	for ip, of := range names {
		var good []string
		for _, n := range of {
			if n = strings.ToLower(n); hostname.MatchString(n) && !reserved(n) && !slices.Contains(good, n) {
				good = append(good, n)
			}
		}
		if a := address(ip); a != "" && len(good) > 0 {
			lines = append(lines, a+" "+strings.Join(good, " ")+"\n")
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

// putNames makes what is between the two marks in /etc/hosts what is on stdin. It is
// written over and not replaced, as Docker has it mounted, and uses nothing but the
// shell, as an image may have no more.
const putNames = `names=$(cat); rest= ours=
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    '# nimbus names {') ours=1 ;;
    '# nimbus names }') ours= ;;
    *) [ -n "$ours" ] || rest="$rest$line
" ;;
  esac
done < /etc/hosts
{ printf '%s' "$rest"; [ -z "$names" ] || printf '# nimbus names {\n%s\n# nimbus names }\n' "$names"; } > /etc/hosts`

// firstNames says that a container has never been told any names, nor tried.
func (c change) firstNames() bool {
	return c.names != c.m.names && c.m.names == dockersOwn && c.m.namesFailed.IsZero()
}

// onlyNames says that a container has all but the names that it should have, and that
// this is not the first time. Those wait for settleNames.
func (c change) onlyNames() bool {
	return c.routes == c.m.routes && c.filter == c.m.filter && !c.firstNames()
}

// settleNames comes after everybody's rules and holds nobody's up: it runs a program
// in each instance, whose root may see to it that this never ends.
func (n *Net) settleNames(ctx context.Context) {
	n.naming.Lock()
	defer n.naming.Unlock()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for _, c := range n.stale() {
		if c.names == c.m.names {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			n.tellNames(ctx, c, true)
		}()
	}
	wg.Wait()
}

// tellTime is how long one instance may take. A machine that is still starting takes
// longer, and is told at the next try.
var tellTime = 15 * time.Second

// firstWords keeps the start of what a program says, which may have no end.
type firstWords struct{ b []byte }

func (f *firstWords) Write(p []byte) (int, error) {
	f.b = append(f.b, p[:min(len(p), 500-len(f.b))]...)
	return len(p), nil
}

// tellNames does so in the container and, where a machine runs in that, in the
// machine as well. One that starts now takes them from the container (machine).
func (n *Net) tellNames(ctx context.Context, c change, machineToo bool) {
	script := putNames
	if machineToo {
		script = `lines=$(cat); put='` + strings.ReplaceAll(putNames, "'", `'\''`) + `'
printf '%s\n' "$lines" | sh -c "$put" || exit 1
[ ! -d /run/machine ] || printf '%s\n' "$lines" | guest sh -c "$put"`
	}
	ctx, cancel := context.WithTimeout(ctx, tellTime)
	defer cancel()
	var said firstWords
	code, err := n.client().ExecStream(ctx, c.m.container, strings.NewReader(c.names), io.Discard, &said, "sh", "-c", script)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d: %q", code, said.b)
	}
	if err == nil {
		n.record(c.m, func(m *member) { m.names, m.namesFailed = c.names, time.Time{} })
	} else if n.record(c.m, func(m *member) { m.namesFailed = time.Now() }) {
		log.Printf("nimbus: %s: the names of its network are as they were: %v", c.m.container, err)
		n.again()
	}
}
