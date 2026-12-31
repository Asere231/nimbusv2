package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const azureDocs = "MicrosoftDocs/azure-docs/%s/articles/role-based-access-control/"

type azureRole struct {
	Role, GUID, Page                                 string
	Actions, NotActions, DataActions, NotDataActions []string
}

// readRoles is every role definition on a page, by GUID.
func readRoles(page string) (map[string]azureRole, error) {
	out := map[string]azureRole{}
	for _, block := range jsonBlock.FindAllStringSubmatch(page, -1) {
		var doc struct {
			Name, RoleName string
			Permissions    []azureRole
		}
		if err := json.Unmarshal([]byte(block[1]), &doc); err != nil {
			return nil, err
		}
		r := azureRole{Role: doc.RoleName, GUID: strings.ToLower(doc.Name)}
		for _, p := range doc.Permissions {
			r.Actions = append(r.Actions, p.Actions...)
			r.NotActions = append(r.NotActions, p.NotActions...)
			r.DataActions = append(r.DataActions, p.DataActions...)
			r.NotDataActions = append(r.NotDataActions, p.NotDataActions...)
		}
		out[r.GUID] = r
	}
	return out, nil
}

var actionRow = regexp.MustCompile("(?im)^> \\| `?(Microsoft\\.[^ `|]+)`? \\|")

func checkAzure(t table) (string, []string, error) {
	raw, err := fetch("https://api.github.com/repos/MicrosoftDocs/azure-docs/commits/main")
	if err != nil {
		return "", nil, err
	}
	var head struct{ SHA string }
	if err := json.Unmarshal([]byte(raw), &head); err != nil || head.SHA == "" {
		return "", nil, fmt.Errorf("no commit: %v", err)
	}
	base := "https://raw.githubusercontent.com/" + fmt.Sprintf(azureDocs, head.SHA)
	raw, err = fetch(fmt.Sprintf("https://api.github.com/repos/MicrosoftDocs/azure-docs/contents/articles/role-based-access-control/permissions?ref=%s", head.SHA))
	if err != nil {
		return "", nil, err
	}
	var files []struct{ Name string }
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return "", nil, err
	}
	var urls, lists []string
	for _, r := range t.Roles {
		if u := base + "built-in-roles/" + r.Page; !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name, ".md") {
			lists = append(lists, base+"permissions/"+f.Name)
		}
	}
	pages, err := fetchAll(append(slices.Clone(urls), lists...))
	if err != nil {
		return "", nil, err
	}
	now, actions := map[string]azureRole{}, map[string]bool{}
	for _, u := range urls {
		roles, err := readRoles(pages[u])
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", u, err)
		}
		for guid, r := range roles {
			now[guid] = r
		}
	}
	for _, u := range lists {
		for _, m := range actionRow.FindAllStringSubmatch(pages[u], -1) {
			actions[strings.ToLower(m[1])] = true
		}
	}
	if len(actions) < 10000 {
		return "", nil, fmt.Errorf("only %d actions were read, so the pages are in another form", len(actions))
	}
	var differs []string
	for _, r := range t.Roles {
		is, ok := now[strings.ToLower(r.GUID)]
		if !ok {
			differs = append(differs, "role "+r.Role+": no longer on "+r.Page)
			continue
		}
		if is.Role != r.Role {
			differs = append(differs, fmt.Sprintf("role %s: called %s now", r.Role, is.Role))
		}
		for _, l := range []struct {
			name     string
			was, now []string
		}{{"actions", r.Actions, is.Actions}, {"notActions", r.NotActions, is.NotActions},
			{"dataActions", r.DataActions, is.DataActions}, {"notDataActions", r.NotDataActions, is.NotDataActions}} {
			if !same(l.was, l.now) {
				differs = append(differs, fmt.Sprintf("role %s: %s gone %v, new %v", r.Role, l.name, without(l.was, l.now), without(l.now, l.was)))
			}
		}
	}
	said := map[string]bool{}
	for _, r := range t.Requests {
		low := strings.ToLower(r.Action)
		if low == "" || said[low] || strings.Contains(low, " ") {
			continue
		}
		said[low] = true
		if listed := actions[low]; listed == (r.Undocumented != "") {
			differs = append(differs, fmt.Sprintf("action %s: in Microsoft's lists is %v, and it says %q here", r.Action, listed, r.Undocumented))
		}
	}
	return fmt.Sprintf("%d roles and %d actions at commit %s", len(t.Roles), len(said), head.SHA), differs, nil
}

func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool {
		return slices.ContainsFunc(b, func(o string) bool { return strings.EqualFold(s, o) })
	})
}
