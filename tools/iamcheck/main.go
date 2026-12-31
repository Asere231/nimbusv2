// Command iamcheck reads the providers' own pages again and says where they no
// longer agree with what Nimbus holds: the managed policies, built-in roles and
// permissions in internal/{aws,azure,gcp}/testdata/iam_checked.json.
//
// It is a development tool in its own module, and the only thing here that goes
// to the network. The tests of the main module compare Nimbus with those files;
// this compares those files with the pages, which no test can do offline.
//
//	go -C tools/iamcheck run .          # all three, about a minute
//	go -C tools/iamcheck run . azure    # one
//
// It exits 1 when something differs. It changes nothing: a difference is read on
// the page by a person, and then goes into the file and the catalogue together.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// table is one cloud's iam_checked.json, as far as the pages can speak to it.
type table struct {
	Policies []struct{ Policy, Version, SHA256 string }
	Roles    []azureRole
	Requests []struct {
		Service, Plane, Request, Action, Undocumented string
		AWSTypes                                      []string
		Permission                                    *string
	}
	AccessPolicies []struct {
		Policy string
		Rows   []string
	}
	Permissions []struct {
		Permission string
		Roles      []string
	}
}

// fetch returns a page's text. It is a variable for the tests.
var fetch = func(url string) (string, error) {
	client := &http.Client{Timeout: time.Minute}
	var last error
	for try := range 3 {
		time.Sleep(time.Duration(try) * 2 * time.Second)
		res, err := client.Get(url)
		if err != nil {
			last = err
			continue
		}
		raw, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err == nil && res.StatusCode == http.StatusOK {
			return string(raw), nil
		}
		last = fmt.Errorf("%s answered %s", url, res.Status)
		if err != nil {
			last = err
		}
	}
	return "", last
}

// fetchAll gets several pages, six at a time.
func fetchAll(urls []string) (map[string]string, error) {
	out, turn := map[string]string{}, make(chan struct{}, 6)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var first error
	for _, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			turn <- struct{}{}
			defer func() { <-turn }()
			text, err := fetch(u)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && first == nil {
				first = err
			}
			out[u] = text
		}()
	}
	wg.Wait()
	return out, first
}

var checks = map[string]func(table) (read string, differs []string, err error){
	"aws": checkAWS, "azure": checkAzure, "gcp": checkGCP,
}

func main() {
	clouds := os.Args[1:]
	if len(clouds) == 0 {
		clouds = []string{"aws", "azure", "gcp"}
	}
	bad := false
	for _, cloud := range clouds {
		check, ok := checks[cloud]
		if !ok {
			fmt.Fprintf(os.Stderr, "iamcheck: %q is not aws, azure or gcp\n", cloud)
			os.Exit(2)
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "internal", cloud, "testdata", "iam_checked.json"))
		var t table
		if err == nil {
			err = json.Unmarshal(raw, &t)
		}
		var read string
		var differs []string
		if err == nil {
			read, differs, err = check(t)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "iamcheck: %s: %v\n", cloud, err)
			os.Exit(2)
		}
		sort.Strings(differs)
		fmt.Printf("%s: read %s, %d differences\n", cloud, read, len(differs))
		for _, d := range differs {
			fmt.Println("  " + d)
		}
		bad = bad || len(differs) > 0
	}
	if bad {
		os.Exit(1)
	}
}
