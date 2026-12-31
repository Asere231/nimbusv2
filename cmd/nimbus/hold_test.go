package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var childLine = regexp.MustCompile(`Nimbus itself is process (\d+)`)

// startHeld is startServer with --hold-ports, and its log.
func startHeld(t *testing.T, bin string) (map[string]int, *lockedLog) {
	t.Helper()
	work := workDir(t)
	for attempt := 1; ; attempt++ {
		var info struct{}
		out := &lockedLog{}
		ports, busy, err := startServerTo(t, bin, work, "azure", &info, out, "--hold-ports")
		if err == nil {
			return ports, out
		}
		if !busy || attempt == 5 {
			t.Fatal(err)
		}
	}
}

func lastChild(t *testing.T, out *lockedLog) int {
	t.Helper()
	all := childLine.FindAllStringSubmatch(out.String(), -1)
	if len(all) == 0 {
		t.Fatalf("no child was named:\n%s", out)
	}
	pid, _ := strconv.Atoi(all[len(all)-1][1])
	return pid
}

// armGroup makes or reads a resource group, so that a restart has something to keep.
func armGroup(t *testing.T, method string, port int) int {
	t.Helper()
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/subscriptions/"+
		"00000000-0000-0000-0000-000000000000/resourceGroups/rg?api-version=2022-09-01", port),
		strings.NewReader(`{"location":"westeurope"}`))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestTheAzurePortAnswersAcrossACrashAndARestart(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the nimbus binary")
	}
	bin := buildNimbus(t)
	ports, out := startHeld(t, bin)
	azure := ports["azure-http-port"] // the same handler with no certificate to trust
	if code := armGroup(t, "PUT", azure); code != 201 {
		t.Fatalf("creating a group answered %d", code)
	}

	// Killed, as a crash would end it. The next request is made at once and
	// must be answered, by the next process, with what the first one kept.
	first := lastChild(t, out)
	p, err := os.FindProcess(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	if code := armGroup(t, "GET", azure); code != 200 {
		t.Errorf("after a crash the group answered %d", code)
	}
	second := lastChild(t, out)
	if second == first {
		t.Errorf("process %d answers, and it was killed", first)
	}

	// The command, from another process, as somebody would type it.
	said, err := exec.Command(bin, "restart", "--ui", fmt.Sprintf("http://127.0.0.1:%d", ports["ui-port"])).CombinedOutput()
	if err != nil {
		t.Fatalf("nimbus restart: %v\n%s\n%s", err, said, out)
	}
	if third := lastChild(t, out); third == second {
		t.Errorf("nimbus restart left process %d", second)
	}
	if code := armGroup(t, "GET", azure); code != 200 {
		t.Errorf("after a restart the group answered %d", code)
	}
}

// Every way of not being able to is said, and nothing is left running.
func TestHoldPortsRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the nimbus binary")
	}
	bin := buildNimbus(t)
	if out, err := exec.Command(bin, "start", "--hold-ports").CombinedOutput(); err == nil ||
		!strings.Contains(string(out), "needs --persist") {
		t.Errorf("without --persist: %v %s", err, out)
	}

	var info struct{}
	var ports map[string]int
	for attempt := 1; ; attempt++ {
		p, busy, err := startServer(t, bin, workDir(t), "azure", &info)
		if err == nil {
			ports = p
			break
		}
		if !busy || attempt == 5 {
			t.Fatal(err)
		}
	}
	ui := fmt.Sprintf("http://127.0.0.1:%d", ports["ui-port"])
	if out, err := exec.Command(bin, "restart", "--ui", ui).CombinedOutput(); err == nil ||
		!strings.Contains(string(out), "does not hold its ports") {
		t.Errorf("a Nimbus that holds nothing: %v %s", err, out)
	}
	res, err := http.Get(ui + "/api/restart")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 405 {
		t.Errorf("GET /api/restart answered %d", res.StatusCode)
	}

	// Another site's page is refused before anything else is looked at.
	foreign, _ := http.NewRequest("POST", ui+"/api/restart", nil)
	foreign.Header.Set("Sec-Fetch-Site", "cross-site")
	if res, err = http.DefaultClient.Do(foreign); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("another page's restart answered %d", res.StatusCode)
	}

	// A port that is taken ends it at once and is not tried again.
	args := []string{"start", "--home", "h", "--persist", "--hold-ports", "--clouds", "aws",
		"--ui-port", fmt.Sprint(ports["ui-port"]), "--aws-port", fmt.Sprint(freePort(t)), "--aws-tls-port", fmt.Sprint(freePort(t))}
	cmd := exec.Command(bin, args...)
	cmd.Dir = workDir(t)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "is busy") || strings.Count(string(out), "Nimbus itself is process") != 1 {
		t.Errorf("a busy port: %v %s", err, out)
	}
}
