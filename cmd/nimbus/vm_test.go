package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

func TestASystemIsKeptOnlyWithItsPublishedChecksum(t *testing.T) {
	const file = "the image"
	sum := sha256.Sum256([]byte(file))
	listed := hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS" {
			fmt.Fprintf(w, "%s *other.img\n%s *disk.img\n", strings.Repeat("0", 64), listed)
			return
		}
		fmt.Fprint(w, file)
	}))
	defer srv.Close()
	s := vm.System{Name: "x", Arch: "amd64", URL: srv.URL + "/disk.img", Sums: srv.URL + "/SHA256SUMS"}
	get := func(s vm.System, dir string) (err error) {
		var want string
		if s.URL, want, err = published(s); err != nil {
			return err
		}
		return downloadSystem(s, dir, want, int64(len(file)))
	}
	dir := t.TempDir()
	if err := get(s, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(s.Local(dir)); err != nil || string(got) != file {
		t.Errorf("%q %v", got, err)
	}
	if info, err := os.Stat(s.Local(dir)); err != nil || info.Mode().Perm()&0o044 != 0o044 {
		t.Error("the container of a machine cannot read it:", info.Mode(), err)
	}

	long := sha512.Sum512([]byte(file)) // as Debian lists them
	listed, dir = hex.EncodeToString(long[:]), t.TempDir()
	if err := get(s, dir); err != nil || s.Local(dir) == "" {
		t.Error(err)
	}

	// As Rocky Linux lists them, and as Amazon names them.
	listed = "SHA256 (al-2023.7.qcow2) = " + hex.EncodeToString(sum[:]) + "\n" + hex.EncodeToString(long[:])
	one := s
	one.URL = srv.URL + "/al-*.qcow2"
	if url, got, err := published(one); err != nil || url != srv.URL+"/al-2023.7.qcow2" || got != hex.EncodeToString(sum[:]) {
		t.Error(url, got, err)
	}

	dir = t.TempDir()
	listed = strings.Repeat("1", 64)
	if err := get(s, dir); err == nil {
		t.Error("another file than the one that is listed was kept")
	}
	s.URL = srv.URL + "/unlisted.img"
	if err := get(s, dir); err == nil {
		t.Error("a file that is not listed was kept")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("left behind:", left)
	}
	if got := commas(244645888) + " " + commas(12) + " " + commas(1000); got != "244,645,888 12 1,000" {
		t.Error(got)
	}
}
