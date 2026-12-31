package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

// `nimbus vm` -- the two downloads that a real virtual machine needs: a
// distribution's own cloud image, and QEMU in a container image. Nothing else in
// Nimbus downloads them, so this command is where a person says yes to it. After
// it everything works with no network.

func machinesDir(home string) string { return filepath.Join(home, "machines") }

// machineImageSize is what building vm.MachineImage downloads, measured
// 2026-12-28 from Alpine's own index: 57 packages. For arm64 it was 58 on 2026-12-30,
// and the 4,190,221 bytes of Alpine itself are counted too.
func machineImageSize(arch string) int64 {
	if arch == "arm64" {
		return 32_619_199
	}
	return 30_399_122
}

func vmCLI(args []string) {
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "nimbus: %v\n", err)
		os.Exit(1)
	}
	usage := func() {
		fmt.Fprintln(os.Stderr, "usage: nimbus vm list [--home DIR]\n       nimbus vm get SYSTEM [--home DIR] [--size] [--newer]")
		os.Exit(2)
	}
	if len(args) == 0 {
		usage()
	}
	verb, name, rest := args[0], "", args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("vm", flag.ExitOnError)
	homeFlag := fs.String("home", defaultHome(), "the directory Nimbus was started with")
	size := fs.Bool("size", false, "say how much would be downloaded, and download nothing")
	newer := fs.Bool("newer", false, "download the image there is now, though one is here; machines keep the one they have")
	_ = fs.Parse(rest)
	if name == "" && fs.NArg() > 0 { // behind the flags
		name = fs.Arg(0)
		_ = fs.Parse(fs.Args()[1:])
	}
	if fs.NArg() > 0 || verb == "get" && name == "" {
		usage()
	}
	home, err := resolveHome(*homeFlag)
	if err != nil {
		fail(err)
	}
	dir := machinesDir(home)
	ctx := context.Background()
	cli := docker.NewCLI()
	// What is downloaded is for Docker's own machine, whatever this program is built
	// for. With no Docker only the size can be asked, of what most computers need.
	arch, archErr := cli.ServerArch(ctx)
	if archErr != nil {
		arch = "amd64"
	}

	switch {
	case verb == "list" && name == "":
		built, _ := cli.ImagePresent(ctx, vm.MachineImage)
		for _, s := range vm.Systems {
			s, ok := s.For(arch)
			here := "not here: nimbus vm get " + s.Name
			if !ok {
				here = "not for this computer: Docker's machine is " + arch
			} else if file := s.Local(dir); file != "" && built {
				here = "here: " + file
			}
			fmt.Printf("%-14s %s, %s\n%-14s %s\n", s.Name, s.Title, s.Arch, "", here)
		}
	case verb == "get":
		s, ok := vm.FindSystem(name, "")
		if !ok {
			fail(fmt.Errorf("there is no system %q; nimbus vm list has those there are", name))
		}
		if archErr != nil && !*size {
			fail(archErr)
		}
		if s, ok = s.For(arch); !ok {
			fail(fmt.Errorf("%s is here for x86-64 only, and Docker's machine is %s, as on a Mac with Apple silicon", s.Name, arch))
		}
		if err := getSystem(ctx, cli, s, dir, *size, *newer); err != nil {
			fail(err)
		}
	default:
		usage()
	}
}

func getSystem(ctx context.Context, cli docker.Client, s vm.System, dir string, sizeOnly, newer bool) error {
	built, err := cli.ImagePresent(ctx, vm.MachineImage)
	if err != nil && !sizeOnly {
		return err
	}
	needed := s.Local(dir) == "" || newer
	var length int64
	var want string
	if needed {
		if s.URL, want, err = published(s); err != nil {
			return err
		}
		if length, err = contentLength(s.URL); err != nil {
			return err
		}
		fmt.Printf("%s: %s bytes (%.0f MB) from %s\n", s.Title, commas(length), float64(length)/1e6, s.URL)
	}
	if !built {
		fmt.Printf("QEMU, for the container it runs in: %s bytes (%.0f MB) from Alpine Linux\n", commas(machineImageSize(s.Arch)), float64(machineImageSize(s.Arch))/1e6)
	}
	if !needed && built {
		fmt.Printf("%s is here already. --newer downloads the one there is now.\n", s.Name)
		return nil
	}
	if sizeOnly {
		return nil
	}
	if needed {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := downloadSystem(s, dir, want, length); err != nil {
			return err
		}
	}
	if !built {
		tmp, err := os.MkdirTemp("", "nimbus-machine-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err := vm.WriteMachineImage(tmp); err != nil {
			return err
		}
		fmt.Println("building the container image", vm.MachineImage)
		if err := cli.Build(ctx, tmp, vm.MachineImage); err != nil {
			return err
		}
	}
	fmt.Printf("%s is ready. An instance that asks for it is a virtual machine: docs/CLIENTS.md says how.\n", s.Name)
	return nil
}

var webClient = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 30 * time.Second}}

func contentLength(url string) (int64, error) {
	resp, err := webClient.Head(url)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength <= 0 {
		return 0, fmt.Errorf("%s answers %s", url, resp.Status)
	}
	return resp.ContentLength, nil
}

// downloadSystem downloads an image beside where it is to be, and puts it there
// when its checksum is the one in the distribution's own list.
func downloadSystem(s vm.System, dir, want string, length int64) error {
	resp, err := webClient.Get(s.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answers %s", s.URL, resp.Status)
	}
	tmp, err := os.CreateTemp(dir, "download-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	sum := sha256.New()
	if len(want) == 2*sha512.Size { // Debian's list
		sum = sha512.New()
	}
	p := &progress{all: length}
	n, err := io.Copy(io.MultiWriter(tmp, sum, p), io.LimitReader(resp.Body, length+1))
	fmt.Println()
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); n != length || got != want {
		return fmt.Errorf("the download is not the file that %s lists: %d bytes with the checksum %s, and it says %s", s.Sums, n, got, want)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Whoever a machine's container runs as reads it, and may not pass over a mode.
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, fmt.Sprintf("%s-%s-%s.img", s.Name, s.Arch, want[:12])))
}

// published is where a system's image is, and the checksum that its distribution
// lists for it.
func published(s vm.System) (url, sum string, err error) {
	resp, err := webClient.Get(s.Sums)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for lines.Scan() {
		f := strings.Fields(lines.Text())
		if len(f) == 4 && f[2] == "=" { // SHA256 (name) = sum, as Rocky Linux lists them
			f = []string{f[3], strings.Trim(f[1], "()")}
		}
		if len(f) != 2 || len(f[0]) != 2*sha256.Size && len(f[0]) != 2*sha512.Size {
			continue
		}
		name := strings.TrimPrefix(f[1], "*")
		if ok, _ := path.Match(path.Base(s.URL), name); ok {
			return strings.TrimSuffix(s.URL, path.Base(s.URL)) + name, strings.ToLower(f[0]), nil
		}
	}
	return "", "", fmt.Errorf("%s does not list %s", s.Sums, path.Base(s.URL))
}

type progress struct{ done, all, said int64 }

func (p *progress) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if now := p.done * 20 / p.all; now != p.said {
		p.said = now
		fmt.Printf("\r%3d%%", now*5)
	}
	return len(b), nil
}

func commas(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
