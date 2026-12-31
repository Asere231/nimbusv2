package docker

import (
	"reflect"
	"strings"
	"testing"
)

func TestAMountsArgument(t *testing.T) {
	for want, m := range map[string]Mount{
		`type=volume,volume-nocopy,src=disks,volume-subpath=at/x,dst=/disks`: {Path: "/disks", Source: "disks", Within: "at/x"},
		`type=bind,src=C:\a b,dst=/x,readonly`:                               {Path: "/x", ReadOnly: true, Source: `C:\a b`},
		`type=volume,volume-nocopy,volume-opt=type=cifs,volume-opt=device=//h/s,"volume-opt=o=addr=h,port=1",dst=/x`: {
			Path: "/x", Options: map[string]string{"type": "cifs", "device": "//h/s", "o": "addr=h,port=1"}},
	} {
		if got := m.arg(); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestSharingVolumes(t *testing.T) {
	own, from, err := ShareVolumes([]int{1, 0, 2}, []map[string]string{{"a": "/a", "b": "/b"}, {"a": "/a"}, {"b": "/b", "a": "/a"}})
	if err != nil || !reflect.DeepEqual(own, [][]string{{"/b"}, {"/a"}, nil}) || !reflect.DeepEqual(from, [][]int{{1}, nil, {0, 1}}) {
		t.Errorf("%v %v %v", own, from, err)
	}
	if _, _, err := ShareVolumes([]int{0, 1}, []map[string]string{{"a": "/a"}, {"a": "/b"}}); err == nil {
		t.Error("one volume at two paths was accepted")
	}
}

// What a failed command said reaches the log and a resource's state, and the
// account key of a share must not.
func TestAFailedRunDoesNotNameItsSecrets(t *testing.T) {
	args := runArgs(RunOptions{Name: "c", Image: "i", Privileged: true, Args: []string{"sh", "-c", "hush"}, Env: map[string]string{"DB": "hush"}, Mounts: []Mount{{
		Path: "/m", Options: map[string]string{"type": "cifs", "device": "//h/s", "o": "addr=h,username=a,password=hush==,vers=3.1.1"}}}})
	got := shown(args)
	if strings.Contains(got, "hush") || !strings.Contains(got, "-e DB ") || !strings.Contains(got, "password=***,vers=3.1.1") || !strings.HasSuffix(got, " i ...") {
		t.Errorf("%s", got)
	}
	if !strings.Contains(strings.Join(args, " "), "password=hush==") {
		t.Error("and the command itself lost it")
	}
	if got := shown([]string{"exec", "-i", "c", "sh", "-c", "hush"}); got != "exec -i c ..." {
		t.Errorf("%s", got)
	}
	if got := subject([]string{"exec", "-i", "c", "sh", "-c", "hush"}); got != "c" {
		t.Errorf("%s", got)
	}
	if got := shown([]string{"image", "rm", "-f", "tag"}); got != "image rm -f tag" {
		t.Errorf("%s", got)
	}
}
