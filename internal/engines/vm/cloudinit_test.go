package vm

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func gzipped(s string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(s))
	_ = z.Close()
	return b.String()
}

// What user data says, that nothing here runs or that cannot be read, is said
// on the console and the rest is done.
func TestWhatCloudInitLeavesOutIsSaid(t *testing.T) {
	for data, want := range map[string]string{
		"echo hi":                                 "neither #! nor #cloud-config",
		"\n#!/bin/sh\necho hi":                    "its first two characters have to be #!",
		"#cloud-config\na: b: c":                  "the cloud-config is left out: line 2",
		"#cloud-config\n- a":                      "the cloud-config is left out",
		"#cloud-config\nruncmd:\n- echo a: b":     "runcmd is left out: entry 1",
		"#cloud-config\nntp: {}\nswap: x":         "the cloud-config's ntp, swap: Nimbus does not do that",
		"#cloud-config\nwrite_files: [{path: a}]": "write_files, entry 1: it needs a path",
		"#cloud-config\nwrite_files: [{path: /a, content: '%', encoding: b64}]":       "the content of /a is not b64",
		"#cloud-config\nwrite_files: [{path: /a, source: {uri: 'http://x'}}]":         "would be downloaded",
		"#cloud-config\nusers: ['a;b']":                                               `"a;b" is no name for a user`,
		"#cloud-config\ngroups: ['$(x)']":                                             `"$(x)" is no name for a group`,
		"#include\nhttp://x":                                                          "Nimbus does not do text/x-include-url",
		"\x1f\x8bnothing":                                                             "the compressed user data cannot be read",
		"Content-Type: multipart/mixed; boundary=b\nMIME-Version: 1.0\n\n--b\n\n#!/x": "the user data's MIME parts cannot be read",
		gzipped(gzipped(gzipped(gzipped(gzipped(gzipped(gzipped("#!/bin/sh"))))))):    "inside user data",
	} {
		first, later := cloudInitScript(data)
		if !strings.Contains(strings.ReplaceAll(first, `'\''`, "'"), want) || strings.Contains(first, "\nrun ") || later != "" {
			t.Errorf("%q: %s", data, strings.TrimPrefix(first, "#!/bin/sh\n"+shRun))
		}
	}
	if first, _ := cloudInitScript("#cloud-config\n{}"); strings.Contains(first, "echo 'cloud-init: ") {
		t.Errorf("nothing was left out: %s", first)
	}
}

// Small user data that unpacks to a lot is refused, however it is divided.
func TestUserDataThatUnpacksToALot(t *testing.T) {
	big := base64.StdEncoding.EncodeToString([]byte(gzipped(strings.Repeat("x", 1<<20))))
	first, _ := cloudInitScript("#cloud-config\nwrite_files:\n" + strings.Repeat("- {path: /a, encoding: gz+b64, content: "+big+"}\n", 50))
	if len(first) > ciMost+100_000 || strings.Count(first, "more than 2 MiB") != 49 && strings.Count(first, "more than 2 MiB") != 48 {
		t.Errorf("%d bytes, %d refused", len(first), strings.Count(first, "more than 2 MiB"))
	}
}

// Only what cloud-init does at each boot is done at the ones after the first.
func TestWhatRunsAtEachBoot(t *testing.T) {
	_, later := cloudInitScript("#cloud-config\nbootcmd: [echo each]\nruncmd: [echo once]")
	if !strings.Contains(later, "echo each") || strings.Contains(later, "echo once") {
		t.Errorf("%s", later)
	}
	if _, later := cloudInitScript("#!/bin/sh\necho once"); later != "" {
		t.Errorf("%s", later)
	}
}

// A later cloud-config replaces an earlier one's keys, or adds to its lists.
func TestSeveralCloudConfigs(t *testing.T) {
	two := func(how string) string {
		return "#cloud-config-archive\n- |\n  #cloud-config\n  runcmd: [echo one]\n- type: text/cloud-config\n  content: |\n    runcmd: [echo two]\n" + how
	}
	first, _ := cloudInitScript(two(""))
	if strings.Contains(first, "echo one") || !strings.Contains(first, "echo two") {
		t.Errorf("replaced: %s", first)
	}
	first, _ = cloudInitScript(two("    merge_how: list(append)+dict(recurse_array)+str()\n"))
	if !strings.Contains(first, "echo one\necho two") {
		t.Errorf("appended: %s", first)
	}
}

func TestALongScriptIsCompressed(t *testing.T) {
	if got := pack("short"); got != base64.StdEncoding.EncodeToString([]byte("short")) {
		t.Errorf("%s", got)
	}
	if got := pack(strings.Repeat("a line of a script\n", 5000)); !strings.HasPrefix(got, "gz:") || len(got) > 2000 {
		t.Errorf("%d characters", len(got))
	}
}

// The document below as Terraform's cloudinit_config sends it, on two images
// that have different shells, users' programs and no cloud-init.
func TestRealCloudInit(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") != "1" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run tests that need a real Docker daemon")
	}
	d := docker.NewCLI()
	ctx := context.Background()
	if err := d.Available(ctx); err != nil {
		t.Skipf("docker not available: %v", err)
	}
	config := `#cloud-config
bootcmd:
  - echo "BOOT $((40+2))"
write_files:
  - path: /etc/app/it's.conf
    permissions: '0640'
    owner: root:daemon
    content: |
      $HOME ` + "`x`" + ` 'q' "p" \n
        in
  - { path: /etc/app/bin, encoding: gz+b64, content: ` + base64.StdEncoding.EncodeToString([]byte(gzipped("\x00\xff\x01"))) + ` }
  - { path: /etc/app/it's.conf, append: true, content: "last\n" }
  - { path: /home/deploy/mine, owner: "deploy:deploy", defer: true, content: x }
groups:
  - builders
users:
  - default
  - name: deploy
    groups: [builders, extra]
    shell: /bin/sh
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys: [ssh-ed25519 AAAA me@x]
runcmd:
  - cd /etc/app
  - [ sh, -c, 'echo "ARGS $1 $(pwd)"', _, "a  b" ]
  - false
  - echo "GROUPS $(id -nG deploy)"
final_message: "DONE it's over"
`
	mime := "Content-Type: multipart/mixed; boundary=\"MIMEBOUNDARY\"\nMIME-Version: 1.0\r\n\r\n" +
		"--MIMEBOUNDARY\r\nContent-Disposition: attachment; filename=\"init.cfg\"\r\nContent-Transfer-Encoding: 7bit\r\nContent-Type: text/cloud-config\r\nMime-Version: 1.0\r\n\r\n" + config + "\r\n" +
		"--MIMEBOUNDARY\r\nContent-Disposition: attachment; filename=\"a-script.sh\"\r\nContent-Transfer-Encoding: base64\r\nContent-Type: text/x-shellscript\r\nMime-Version: 1.0\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte("#!/bin/bash\necho \"SCRIPT ${BASH_VERSION:+bash}\"\n")) + "\r\n--MIMEBOUNDARY--\r\n"
	for image, script := range map[string]string{"alpine:3.20": "SCRIPT \n", "ubuntu:24.04": "SCRIPT bash\n", "debian:12": "SCRIPT bash\n"} {
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			if ok, _ := d.ImagePresent(ctx, image); !ok {
				if err := d.Pull(ctx, image); err != nil {
					t.Skipf("cannot pull %s: %v", image, err)
				}
			}
			e := New(Config{NamePrefix: "nimbus-vmtest"}, d)
			i := &Instance{ResourceID: "i-cloud-init-" + image, Name: "ci", Image: image, CloudInit: gzipped(mime)}
			t.Cleanup(func() { _ = e.Delete(context.Background(), i) })
			if err := e.Start(ctx, i); err != nil {
				t.Fatal(err)
			}
			console := func(end string, times int) string {
				for end2 := time.Now().Add(30 * time.Second); ; time.Sleep(300 * time.Millisecond) {
					out, _ := e.Logs(ctx, i, time.Time{})
					if strings.Count(string(out), end) >= times {
						return string(out)
					}
					if time.Now().After(end2) {
						t.Fatalf("it never said %q %d times:\n%s", end, times, out)
					}
				}
			}
			got := console("nimbus: instance ready", 1)
			at := 0
			for _, want := range []string{"BOOT 42\n", script, "ARGS a  b /etc/app\n", "GROUPS deploy builders extra\n", "DONE it's over\n", "boot script finished"} {
				n := strings.Index(got[at:], want)
				if n < 0 {
					t.Fatalf("no %q in its place:\n%s", want, got)
				}
				at += n
			}
			ask := func(cmd string) string {
				out, err := e.Exec(ctx, i, "sh", "-c", cmd)
				if err != nil {
					t.Errorf("%s: %v", cmd, err)
				}
				return string(out)
			}
			for cmd, want := range map[string]string{
				`cat "/etc/app/it's.conf"`:                                            "$HOME `x` 'q' \"p\" \\n\n  in\nlast\n",
				`stat -c '%a %U %G' "/etc/app/it's.conf" /home/deploy/.ssh`:           "644 root root\n700 deploy deploy\n",
				`od -An -tx1 /etc/app/bin | tr -d ' \n'`:                              "00ff01",
				`stat -c '%a %U' /home/deploy/mine /home/deploy/.ssh/authorized_keys`: "644 deploy\n600 deploy\n",
				`cat /etc/sudoers.d/90-cloud-init-users`:                              "deploy ALL=(ALL) NOPASSWD:ALL\n",
				`test -s /var/lib/cloud/instance/boot-finished && echo yes`:           "yes\n",
				`grep -c "BOOT 42" /var/log/cloud-init-output.log`:                    "1\n",
			} {
				if out := ask(cmd); out != want {
					t.Errorf("%s: %q, want %q", cmd, out, want)
				}
			}
			if err := e.Restart(ctx, i); err != nil {
				t.Fatal(err)
			}
			got = console("BOOT 42\n", 2)
			if strings.Count(got, "SCRIPT") != 1 || strings.Count(got, "DONE") != 1 {
				t.Errorf("run again at the second boot:\n%s", got)
			}
		})
	}
}
