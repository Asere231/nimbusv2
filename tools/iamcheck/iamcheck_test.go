package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const policyMD = "**Policy version:** v3 (default)\n\n```json\n{ \"Version\" : \"2012-10-17\", \"Statement\" : [ ] }\n```\n"

const accessMD = `# Page
## List all policies
text
## AmazonEKSSecretReaderPolicy
 **ARN** – ` + "` arn:aws:eks::aws:cluster-access-policy/AmazonEKSSecretReaderPolicy`" + `
| Kubernetes API groups | Kubernetes resources | Kubernetes verbs (permissions) |
| --- | --- | --- |
|  |  ` + "`secrets`  |  `get`, `list`" + `  |
## AmazonEKSProsePolicy
 **ARN** – ` + "` arn:aws:eks::aws:cluster-access-policy/AmazonEKSProsePolicy`\nIt reads nodes.\n"

func TestAPageIsRead(t *testing.T) {
	version, digest, err := readPolicy(policyMD)
	if err != nil || version != "v3" || len(digest) != 64 {
		t.Errorf("policy: %s %s %v", version, digest, err)
	}
	if _, _, err := readPolicy("<html>moved</html>"); err == nil {
		t.Error("a page in another form was read as a policy")
	}
	want := map[string][]string{"AmazonEKSSecretReaderPolicy": {" |  | secrets | get, list"}, "AmazonEKSProsePolicy": {}}
	if got := readAccessPolicies(accessMD); !reflect.DeepEqual(got, want) {
		t.Errorf("access policies: %q", got)
	}
	roles, err := readRoles("## AcrPull\n```json\n{\"name\":\"7F95\",\"roleName\":\"AcrPull\",\"permissions\":[{\"actions\":[\"a/read\"],\"notActions\":[],\"dataActions\":[\"b/read\"]}]}\n```\n")
	if r := roles["7f95"]; err != nil || r.Role != "AcrPull" || !same(r.Actions, []string{"A/read"}) || !same(r.DataActions, []string{"b/read"}) {
		t.Errorf("roles: %+v %v", roles, err)
	}
	got := readPermissions("| #### `run.services.get` | [Owner](x) (`roles/owner`) (`roles/run.viewer`) |\n| #### Cloud Run Admin (`roles/run.admin`) | `run.services.get` |\n")
	if !reflect.DeepEqual(got, map[string][]string{"run.services.get": {"roles/owner", "roles/run.viewer"}}) {
		t.Errorf("permissions: %v", got)
	}
}

// Each kind of change is said, and what has not changed is not.
func TestAChangeIsSaid(t *testing.T) {
	defer func(f func(string) (string, error)) { fetch = f }(fetch)
	fetch = func(url string) (string, error) {
		switch {
		case strings.HasSuffix(url, "/P.md"):
			return policyMD, nil
		case url == accessPage:
			return accessMD, nil
		case strings.HasSuffix(url, "/sqs.json"):
			return `{"Actions":[{"Name":"SendMessage","Resources":[{"Name":"queue"}]}]}`, nil
		case strings.HasSuffix(url, "/run.md.txt"):
			return "| #### `run.services.get` | (`roles/owner`) (`roles/not.bundled`) |\n", nil
		}
		return "", fmt.Errorf("asked for %s", url)
	}
	_, digest, _ := readPolicy(policyMD)
	aws := func(version string, types []string, rows ...string) table {
		var t table
		t.Policies = append(t.Policies, struct{ Policy, Version, SHA256 string }{"P", version, digest})
		t.Requests = make([]struct {
			Service, Plane, Request, Action, Undocumented string
			AWSTypes                                      []string
			Permission                                    *string
		}, 1)
		t.Requests[0].Action, t.Requests[0].AWSTypes = "sqs:SendMessage", types
		for _, p := range []string{"AmazonEKSSecretReaderPolicy", "AmazonEKSProsePolicy"} {
			t.AccessPolicies = append(t.AccessPolicies, struct {
				Policy string
				Rows   []string
			}{Policy: p})
		}
		t.AccessPolicies[0].Rows = rows
		return t
	}
	row := " |  | secrets | get, list"
	for want, tab := range map[string]table{
		"":                                    aws("v3", []string{"queue"}, row),
		"policy P: v2":                        aws("v2", []string{"queue"}, row),
		"action sqs:SendMessage":              aws("v3", []string{"topic"}, row),
		"access policy AmazonEKSSecretReader": aws("v3", []string{"queue"}, " |  | secrets | get"),
	} {
		_, differs, err := checkAWS(tab)
		if err != nil || (want == "") != (len(differs) == 0) || len(differs) > 1 || want != "" && !strings.HasPrefix(differs[0], want) {
			t.Errorf("%q: %v %v", want, differs, err)
		}
	}
	var g table
	for _, roles := range [][]string{{"roles/owner"}, {"roles/owner", "roles/run.viewer"}} {
		g.Permissions = []struct {
			Permission string
			Roles      []string
		}{{"run.services.get", roles}}
		_, differs, err := checkGCP(g)
		if err != nil || len(differs) != len(roles)-1 {
			t.Errorf("%v: %v %v", roles, differs, err)
		}
	}
}
