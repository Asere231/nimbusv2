package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Asere231/nimbusv2/internal/hold"
	"github.com/Asere231/nimbusv2/internal/ui"
)

// nimbus start --hold-ports
//
// The process somebody starts holds the ports and runs the server as its child
// (internal/hold says why). It decides one thing: whether a child that has ended
// is started again.
//
//   - It asked to be (`nimbus restart`, exitRestart): yes, at once. The program
//     is looked up again, so a newer build in the same place is what starts.
//   - It ended by itself with 0, as after Ctrl-C, or the front was told to stop: no.
//   - It crashed or was killed: yes. One that keeps failing is given up, because
//     ports that answer nobody are worse than closed ones.

// exitRestart is the child's word that it wants to be started again.
const exitRestart = 75

// mostFailures is how many children in a row may fail before it is given up.
const mostFailures = 5

// longEnough is how long a child has to serve to count as having worked.
const longEnough = 10 * time.Second

func holdPorts(args []string) int {
	self, err := os.Executable()
	if err != nil {
		log.Printf("--hold-ports: %v", err)
		return 1
	}
	front, err := hold.NewFront()
	if err != nil {
		log.Printf("--hold-ports: %v", err)
		return 1
	}
	defer front.Close()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	served, failures := false, 0
	for {
		cmd := exec.Command(self, append([]string{"start"}, args...)...)
		cmd.Env = append(os.Environ(), front.Env())
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		ready := front.Ready()
		if err := cmd.Start(); err != nil {
			log.Printf("--hold-ports: %v", err)
			return 1
		}
		fmt.Printf("  holding the ports; Nimbus itself is process %d\n", cmd.Process.Pid)
		ended := make(chan struct{})
		go func() { _ = cmd.Wait(); close(ended) }()

		var since time.Time
		stopping := false
		for running := true; running; {
			select {
			case <-ready:
				served, since, ready = true, time.Now(), nil
			case <-stop:
				// On a terminal the child has had the Ctrl-C as well. A child
				// that is not ready yet watches nothing, so it is ended.
				stopping = true
				front.StopChild()
				if ready != nil {
					_ = cmd.Process.Kill()
				}
			case <-ended:
				running = false
			}
		}
		front.Gone()
		code := cmd.ProcessState.ExitCode()
		switch {
		case stopping, code == 0:
			return 0
		case !served:
			return code // it never worked: a busy port, a wrong flag
		case code == exitRestart:
			failures = 0
			continue
		}
		if !since.IsZero() && time.Since(since) > longEnough {
			failures = 0
		}
		if failures++; failures >= mostFailures {
			log.Printf("Nimbus ended %d times in a row (%s), so the ports are given back", failures, cmd.ProcessState)
			return 1
		}
		log.Printf("Nimbus ended by itself (%s). Starting it again; its ports stay open", cmd.ProcessState)
		select {
		case <-time.After(time.Duration(failures-1) * time.Second):
		case <-stop:
			return 0
		}
	}
}

// joinFront is the child's side: nil when nobody holds the ports. The variable
// carries a secret and is removed before anything else is started with it.
func joinFront() (*hold.Child, error) {
	env := os.Getenv(hold.EnvName)
	if env == "" {
		return nil, nil
	}
	_ = os.Unsetenv(hold.EnvName)
	return hold.Join(env)
}

// restartRoute adds POST /api/restart to the visualizer's routes. The answer is
// sent before anything ends.
func restartRoute(next http.Handler, held bool, restart chan<- struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", next)
	// Behind the same guard as the visualizer's own writes: a page on another
	// site may not restart anything.
	mux.Handle("/api/restart", ui.SameSiteWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if !held {
			http.Error(w, "this Nimbus does not hold its ports: start it with --persist --hold-ports, "+
				"or stop it and start it by hand", http.StatusConflict)
			return
		}
		select {
		case restart <- struct{}{}:
		default: // one is already on its way
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "restarting"})
	})))
	return mux
}

// restartCLI is `nimbus restart`.
func restartCLI(args []string) {
	fs := flag.NewFlagSet("restart", flag.ExitOnError)
	uiURL := fs.String("ui", "http://localhost:4700", "the running visualizer to ask")
	_ = fs.Parse(args)
	if err := askRestart(*uiURL); err != nil {
		fmt.Fprintf(os.Stderr, "nimbus restart: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Nimbus has started again.")
}

// askRestart asks for a restart and waits until the next one answers. Both are
// asked for by the id each process makes for itself, since the port never closes.
func askRestart(uiURL string) error {
	uiURL = strings.TrimRight(uiURL, "/")
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	before, err := processID(client, uiURL)
	if err != nil {
		return fmt.Errorf("%w. Is Nimbus running?", err)
	}
	res, err := client.Post(uiURL+"/api/restart", "application/json", nil)
	if err != nil {
		return err
	}
	said, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(said)))
	}
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if now, err := processID(client, uiURL); err == nil && now != before {
			return nil
		}
	}
	return errors.New("it was asked, and no new one has answered in two minutes; look at what it printed")
}

func processID(client *http.Client, uiURL string) (string, error) {
	res, err := client.Get(uiURL + "/api/info")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var info struct {
		Started string `json:"started"`
	}
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		return "", err
	}
	return info.Started, nil
}
