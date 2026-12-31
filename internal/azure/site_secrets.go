package azure

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// What a site holds and a read of it does not say: its app settings, its
// connection strings and the account keys of its storage mounts.
// Azure answers both to POST .../config/{what}/list alone, which a Reader may
// not call. A site, its config/web and a listing leave them out. A virtual
// machine's custom data and its administrator's password Azure answers to nobody.

// withoutSecrets is a response without them. They are known by their shape,
// so every way a site's body can be answered goes through one place.
func withoutSecrets(raw []byte) []byte {
	if !slices.ContainsFunc([]string{`"appSettings"`, `"connectionStrings"`, `"accessKey"`, `"customData"`, `"adminPassword"`},
		func(name string) bool { return bytes.Contains(raw, []byte(name)) }) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if dec.Decode(&body) != nil {
		return raw
	}
	props, _ := body["properties"].(map[string]any)
	cfg, _ := props["siteConfig"].(map[string]any)
	// The site's own, then a config child's, whose properties are the settings
	// (config/web) or the mounts by name (config/azurestorageaccounts).
	for _, m := range []map[string]any{cfg, props} {
		for _, k := range []string{"appSettings", "connectionStrings"} {
			if _, ok := m[k].([]any); ok {
				delete(m, k)
			}
		}
		mounts, _ := m["azureStorageAccounts"].(map[string]any)
		for _, of := range []map[string]any{mounts, m} {
			for _, v := range of {
				if mount, _ := v.(map[string]any); mount["mountPath"] != nil {
					delete(mount, "accessKey")
				}
			}
		}
	}
	// A machine's, and a scale set's.
	for _, osProfile := range []map[string]any{objAt(props, "osProfile"), objAt(props, "virtualMachineProfile", "osProfile")} {
		delete(osProfile, "customData")
		delete(osProfile, "adminPassword")
	}
	return mustJSON(body)
}

// isSiteSecrets reports whether a site's configuration is one that is nothing
// but secrets by name.
func isSiteSecrets(name string) bool { return eq(name, "appsettings") || eq(name, "connectionstrings") }

// readable is a stored resource as a read answers it: a site's configuration of
// that kind, or a slot's, without what is in it.
func readable(raw []byte) []byte {
	if bytes.Contains(raw, []byte(`/config`)) {
		var body map[string]any
		if json.Unmarshal(raw, &body) == nil && isSiteSecrets(str(body["name"])) &&
			strings.HasPrefix(strings.ToLower(str(body["type"])), "microsoft.web/sites/") {
			body["properties"] = map[string]any{}
			return mustJSON(body)
		}
	}
	return withoutSecrets(raw)
}

// addConnectionStrings gives an app its connection strings, each under its name
// with its type before it (Microsoft's "Configure an App Service app", read
// 2026-12-28).
func addConnectionStrings(env map[string]string, cfg map[string]any) {
	for _, raw := range toList(cfg["connectionStrings"]) {
		e, _ := raw.(map[string]any)
		kind := strings.ToUpper(str(e["type"]))
		switch kind {
		case "SQLSERVER":
			kind = "SQL"
		case "":
			kind = "CUSTOM"
		}
		if name := str(e["name"]); name != "" {
			env[kind+"CONNSTR_"+name] = str(e["connectionString"])
		}
	}
}

// keepSiteSecrets keeps what a write of a site does not name: a client that
// reads the site, changes something and writes it back has not seen them.
func keepSiteSecrets(props, existing map[string]any) {
	cfg, _ := props["siteConfig"].(map[string]any)
	had, _ := existing["properties"].(map[string]any)
	hadCfg, _ := had["siteConfig"].(map[string]any)
	for _, k := range []string{"appSettings", "connectionStrings", "azureStorageAccounts"} {
		if hadCfg[k] == nil || cfg[k] != nil {
			continue
		}
		if cfg == nil {
			cfg = map[string]any{}
			props["siteConfig"] = cfg
		}
		cfg[k] = hadCfg[k]
	}
	mounts, _ := cfg["azureStorageAccounts"].(map[string]any)
	before, _ := hadCfg["azureStorageAccounts"].(map[string]any)
	keepMountKeys(mounts, before)
}

// keepMountKeys gives a mount written without its key the one it had.
func keepMountKeys(mounts, before map[string]any) {
	for name, v := range mounts {
		mount, _ := v.(map[string]any)
		old, _ := before[name].(map[string]any)
		if mount != nil && mount["accessKey"] == nil && old["accessKey"] != nil {
			mount["accessKey"] = old["accessKey"]
		}
	}
}
