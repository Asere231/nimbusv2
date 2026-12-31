package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const googlePage = "https://docs.cloud.google.com/iam/docs/roles-permissions/%s.md.txt"

var (
	permissionRow = regexp.MustCompile("(?m)^\\| #+ `([^`]+)` \\|(.*)$")
	roleName      = regexp.MustCompile("`(roles/[^`]+)`")
)

// readPermissions is, for each permission with a row of its own, the roles that
// row names.
func readPermissions(page string) map[string][]string {
	out := map[string][]string{}
	for _, m := range permissionRow.FindAllStringSubmatch(page, -1) {
		roles := []string{}
		for _, r := range roleName.FindAllStringSubmatch(m[2], -1) {
			roles = append(roles, r[1])
		}
		out[m[1]] = roles
	}
	return out
}

func checkGCP(t table) (string, []string, error) {
	bundled := map[string]bool{}
	var urls []string
	for _, p := range t.Permissions {
		for _, r := range p.Roles {
			bundled[r] = true
		}
		service, _, _ := strings.Cut(p.Permission, ".")
		if u := fmt.Sprintf(googlePage, service); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}
	pages, err := fetchAll(urls)
	if err != nil {
		return "", nil, err
	}
	now := map[string][]string{}
	for _, page := range pages {
		for p, roles := range readPermissions(page) {
			now[p] = roles
		}
	}
	var differs []string
	for _, p := range t.Permissions {
		roles, ok := now[p.Permission]
		if !ok {
			differs = append(differs, "permission "+p.Permission+": no longer on Google's page")
			continue
		}
		roles = slices.DeleteFunc(slices.Clone(roles), func(r string) bool { return !bundled[r] })
		if !same(roles, p.Roles) {
			differs = append(differs, fmt.Sprintf("permission %s: taken from %v, given to %v", p.Permission, without(p.Roles, roles), without(roles, p.Roles)))
		}
	}
	return fmt.Sprintf("%d permissions on %d pages", len(t.Permissions), len(urls)), differs, nil
}
