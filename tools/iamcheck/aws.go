package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	policyPage  = "https://docs.aws.amazon.com/aws-managed-policy/latest/reference/%s.md"
	accessPage  = "https://docs.aws.amazon.com/eks/latest/userguide/access-policy-permissions.md"
	servicePage = "https://servicereference.us-east-1.amazonaws.com/v1/%s/%s.json"
)

var (
	policyVersion = regexp.MustCompile(`\*\*Policy version:\*\* (v\d+)`)
	jsonBlock     = regexp.MustCompile("(?s)```json\\s*(.*?)```")
)

// readPolicy is a managed policy's version, and the digest of its document with
// the keys in order and no spaces.
func readPolicy(page string) (version, digest string, err error) {
	v, block := policyVersion.FindStringSubmatch(page), jsonBlock.FindStringSubmatch(page)
	if v == nil || block == nil {
		return "", "", fmt.Errorf("the page has no version or no document")
	}
	var doc any
	if err := json.Unmarshal([]byte(block[1]), &doc); err != nil {
		return "", "", err
	}
	canonical, _ := json.Marshal(doc)
	return v[1], fmt.Sprintf("%x", sha256.Sum256(canonical)), nil
}

// readAccessPolicies is the table of every EKS access policy on the page, which
// is empty for one that the page only describes. A row is API groups,
// nonResourceURLs, resources and verbs.
func readAccessPolicies(page string) map[string][]string {
	out := map[string][]string{}
	for _, part := range strings.Split(page, "\n## ")[1:] {
		name, text, _ := strings.Cut(part, "\n")
		name = strings.TrimSpace(name)
		if !strings.Contains(text, "cluster-access-policy/"+name+"`") {
			continue
		}
		rows := []string{}
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| ---") || strings.HasPrefix(line, "| Kubernetes API") {
				continue
			}
			cells := strings.Split(strings.Trim(line, "|"), "|")
			for i, c := range cells {
				cells[i] = strings.Join(strings.Fields(strings.ReplaceAll(c, "`", "")), " ")
			}
			if len(cells) == 3 {
				cells = slices.Insert(cells, 1, "")
			}
			rows = append(rows, strings.Join(cells, " | "))
		}
		out[name] = rows
	}
	return out
}

func checkAWS(t table) (string, []string, error) {
	urls := []string{accessPage}
	for _, p := range t.Policies {
		urls = append(urls, fmt.Sprintf(policyPage, p.Policy))
	}
	services := map[string]bool{}
	for _, r := range t.Requests {
		if service, _, ok := strings.Cut(r.Action, ":"); ok && !services[service] {
			services[service] = true
			urls = append(urls, fmt.Sprintf(servicePage, service, service))
		}
	}
	pages, err := fetchAll(urls)
	if err != nil {
		return "", nil, err
	}
	var differs []string
	for _, p := range t.Policies {
		version, digest, err := readPolicy(pages[fmt.Sprintf(policyPage, p.Policy)])
		switch {
		case err != nil:
			return "", nil, fmt.Errorf("%s: %w", p.Policy, err)
		case version != p.Version || digest != p.SHA256:
			differs = append(differs, fmt.Sprintf("policy %s: %s %s here, %s %s on the page", p.Policy, p.Version, p.SHA256[:12], version, digest[:12]))
		}
	}
	access := readAccessPolicies(pages[accessPage])
	if len(access) == 0 {
		return "", nil, fmt.Errorf("%s has no access policies, so it is in another form", accessPage)
	}
	for _, p := range t.AccessPolicies {
		rows, ok := access[p.Policy]
		if !ok {
			differs = append(differs, "access policy "+p.Policy+": no longer on the page")
		} else if !same(rows, p.Rows) {
			differs = append(differs, fmt.Sprintf("access policy %s: gone %q, new %q", p.Policy, without(p.Rows, rows), without(rows, p.Rows)))
		}
		delete(access, p.Policy)
	}
	for name := range access {
		differs = append(differs, "access policy "+name+": new on the page")
	}
	types := map[string][]string{} // by action
	for service := range services {
		var doc struct {
			Actions []struct {
				Name      string
				Resources []struct{ Name string }
			}
		}
		if err := json.Unmarshal([]byte(pages[fmt.Sprintf(servicePage, service, service)]), &doc); err != nil {
			return "", nil, fmt.Errorf("%s: %w", service, err)
		}
		for _, a := range doc.Actions {
			names := []string{}
			for _, r := range a.Resources {
				names = append(names, r.Name)
			}
			types[service+":"+a.Name] = names
		}
	}
	said := map[string]bool{}
	for _, r := range t.Requests {
		now, known := types[r.Action]
		key := fmt.Sprint(r.Action, r.AWSTypes)
		if r.Action == "" || said[key] {
			continue
		}
		said[key] = true
		if !known {
			if r.AWSTypes != nil {
				differs = append(differs, "action "+r.Action+": no longer in AWS's reference")
			}
			continue
		}
		// A row may name only the types that its own request is about.
		if len(now) > 0 && slices.Contains(r.AWSTypes, "any") {
			continue
		}
		if len(without(r.AWSTypes, now)) > 0 || len(r.AWSTypes) == 0 && len(now) > 0 {
			differs = append(differs, fmt.Sprintf("action %s: types %v here, %v in the reference", r.Action, r.AWSTypes, now))
		}
	}
	return fmt.Sprintf("%d policies, %d EKS access policies and %d actions", len(t.Policies), len(t.AccessPolicies), len(said)), differs, nil
}

// same compares two lists without regard to order or case.
func same(a, b []string) bool {
	fold := func(in []string) []string {
		out := make([]string, len(in))
		for i, s := range in {
			out[i] = strings.ToLower(s)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(fold(a), fold(b))
}
