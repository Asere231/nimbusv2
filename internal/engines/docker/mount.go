package docker

import (
	"encoding/csv"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Mount is something mounted into a container that goes when the container
// does: a directory of this machine, or with Options a volume of Docker's local
// driver, such as a file share. That one has no name, so Docker removes it with
// its container and there is nothing here to keep track of.
type Mount struct {
	Path     string // in the container
	ReadOnly bool
	Source   string            // the directory
	Options  map[string]string // the volume's: type, device and o
	// Within makes Source a named volume, of which only this directory is
	// mounted. Docker has that since its version 26.
	Within string
}

// arg is the mount as --mount takes it: one line of CSV.
func (m Mount) arg() string {
	f := []string{"type=bind", "src=" + m.Source}
	if m.Options != nil {
		f = []string{"type=volume", "volume-nocopy"} // or the image's files are copied into an empty share
		for _, k := range []string{"type", "device", "o"} {
			f = append(f, "volume-opt="+k+"="+m.Options[k])
		}
	}
	if m.Within != "" {
		f = []string{"type=volume", "volume-nocopy", "src=" + m.Source, "volume-subpath=" + m.Within}
	}
	f = append(f, "dst="+m.Path)
	if m.ReadOnly {
		f = append(f, "readonly")
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(f)
	w.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

// password is a mount's password: what follows it in o is a comma, or the quote
// that the CSV has around it.
var password = regexp.MustCompile(`password=[^,"]*`)

// shown is a command line for an error message, which reaches the log and a
// resource's own state: without the values of a container's environment, a
// mount's password, and what the container is to run, which may be a script with
// anything in it.
func shown(args []string) string {
	out := slices.Clone(args)
	if len(out) == 0 || (out[0] != "run" && out[0] != "exec") {
		return strings.Join(out, " ")
	}
	for i := 1; i < len(out); i++ {
		switch flag := out[i]; {
		case !strings.HasPrefix(flag, "-"): // the image or the container
			if i+1 < len(out) {
				out = append(out[:i+1], "...")
			}
			return strings.Join(out, " ")
		case flag == "-d" || flag == "-i" || flag == "--rm" || flag == "--privileged" || i+1 == len(out):
			// The flags without a value, of those that Nimbus uses.
		case flag == "-e":
			i++
			out[i], _, _ = strings.Cut(out[i], "=")
		case flag == "--mount":
			i++
			out[i] = password.ReplaceAllString(out[i], "password=***")
		default:
			i++
		}
	}
	return strings.Join(out, " ")
}

// ShareVolumes works out who has the empty volumes that containers mount by
// name. where is each container's, from a volume's name to its path, and order
// the order they start in. The first to start that mounts a volume owns it, at
// the paths in own, and the others have it from the containers at the places in
// from: the one way Docker shares a volume that has no name, so the path has to
// be the same in each.
func ShareVolumes(order []int, where []map[string]string) (own [][]string, from [][]int, err error) {
	own, from = make([][]string, len(where)), make([][]int, len(where))
	first := map[string]int{}
	for _, i := range order {
		for name, path := range where[i] {
			j, owned := first[name]
			switch {
			case !owned:
				first[name] = i
				own[i] = append(own[i], path)
			case where[j][name] != path:
				return nil, nil, fmt.Errorf("the volume %q is shared, and Nimbus shares one only at the same path in each container", name)
			case !slices.Contains(from[i], j):
				from[i] = append(from[i], j)
			}
		}
		slices.Sort(own[i])
		slices.Sort(from[i])
	}
	return own, from, nil
}
