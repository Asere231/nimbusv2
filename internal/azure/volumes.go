package azure

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// The volumes of container apps and of jobs, and the file shares that a web or
// function app has mounted.
//
// Microsoft's page on storage mounts (storage-mounts.md, read 2026-12-27) has
// four kinds: EmptyDir, which every container of one replica can have, init
// containers too; AzureFile, by the name of a storage of the environment;
// NfsAzureFile; and Secret, one file for each secret. Until that day Nimbus
// kept every one of them and mounted nothing.
//
// A share is mounted by Docker itself, over SMB, from Nimbus's own port: see
// files_port.go. So a program in the container sees an ordinary directory, as
// it does on Azure.

const typeEnvironmentStorage = "Microsoft.App/managedEnvironments/storages"

// volumeUse is what one container of a template has mounted.
type volumeUse struct {
	name   string
	own    []string // empty volumes of its own
	from   []int    // the containers it has empty volumes from, by their place
	files  []shareUse
	secret []secretUse
}

type shareUse struct {
	storage, sub, path, options string
	nfs                         bool
}

type secretUse struct {
	path  string
	files map[string]string // file name to secret; nil is every one
}

func badVolume(format string, a ...any) *armError {
	return &armError{400, "ContainerAppInvalidVolume", fmt.Sprintf(format, a...)}
}

// goodFileName reports a path that stays in its directory, on every host.
func goodFileName(p string) bool {
	return filepath.IsLocal(p) && !strings.ContainsAny(p, "\\:\x00") && path.Clean(p) != "."
}

func goodMountPath(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) != "/" && !strings.ContainsAny(p, "\",:\n\r")
}

// readVolumes works out what each container of a template mounts: the init
// containers first, then the others. volumes is the template's list. app is
// false for a job, whose first container starts last.
func readVolumes(volumes any, inits, containers []any, app bool) ([]volumeUse, *armError) {
	type volume struct {
		kind, storage, options string
		nfs                    bool
		secrets                map[string]string
	}
	known := map[string]volume{}
	for _, raw := range toList(volumes) {
		v, _ := raw.(map[string]any)
		name := str(v["name"])
		if _, twice := known[name]; twice || name == "" {
			return nil, badVolume("Each volume needs a name of its own, and '%s' is not one.", name)
		}
		out := volume{kind: strings.ToLower(str(v["storageType"])), storage: str(v["storageName"]), options: str(v["mountOptions"])}
		switch out.kind {
		case "", "emptydir": // the spec: "If not provided, use EmptyDir."
			out.kind = "emptydir"
		case "azurefile", "nfsazurefile":
			if out.storage == "" {
				return nil, badVolume("The volume '%s' is an %s and has no storageName.", name, str(v["storageType"]))
			}
			known := shareOptions
			if out.kind == "nfsazurefile" {
				known = nfsOptions
			}
			if bad := badOption(out.options, known); bad != "" {
				return nil, badVolume("The volume '%s' has the mount option '%s', which Nimbus does not pass on. It knows: %s.",
					name, bad, strings.Join(known, ", "))
			}
			out.nfs, out.kind = out.kind == "nfsazurefile", "azurefile"
		case "secret":
			for _, raw := range toList(v["secrets"]) {
				sec, _ := raw.(map[string]any)
				ref, file := str(sec["secretRef"]), str(sec["path"])
				if file == "" {
					file = ref
				}
				if !goodFileName(file) {
					return nil, badVolume("The volume '%s' puts a secret at '%s', which is not a path in the volume.", name, file)
				}
				if out.secrets == nil {
					out.secrets = map[string]string{}
				}
				out.secrets[file] = ref
			}
		default:
			return nil, badVolume("The volume '%s' is a %s, which Nimbus does not serve: it has EmptyDir, AzureFile, NfsAzureFile and Secret.",
				name, str(v["storageType"]))
		}
		known[name] = out
	}

	all := append(slices.Clone(inits), containers...)
	uses := make([]volumeUse, len(all))
	where := make([]map[string]string, len(all))
	for i, raw := range all {
		c, _ := raw.(map[string]any)
		uses[i].name, where[i] = str(c["name"]), map[string]string{}
		paths := map[string]bool{}
		for _, raw := range toList(c["volumeMounts"]) {
			m, _ := raw.(map[string]any)
			name, at, sub := str(m["volumeName"]), str(m["mountPath"]), str(m["subPath"])
			v, ok := known[name]
			switch {
			case !ok:
				return nil, badVolume("The container '%s' mounts the volume '%s', and the template has none of that name.", uses[i].name, name)
			case !goodMountPath(at):
				return nil, badVolume("The container '%s' cannot have a volume at '%s': it needs an absolute path, without ':', ',' or quotes.", uses[i].name, at)
			case paths[path.Clean(at)]:
				return nil, badVolume("The container '%s' has two volumes at '%s'.", uses[i].name, at)
			case sub != "" && v.kind != "azurefile":
				return nil, badVolume("The container '%s' mounts a subPath of '%s', which Nimbus does for file shares alone.", uses[i].name, name)
			case sub != "" && !goodSubPath(sub):
				return nil, badVolume("The subPath '%s' is not a path in the volume.", sub)
			}
			at = path.Clean(at)
			paths[at] = true
			switch v.kind {
			case "emptydir":
				if _, twice := where[i][name]; twice {
					return nil, badVolume("The container '%s' mounts the volume '%s' twice.", uses[i].name, name)
				}
				where[i][name] = at
			case "azurefile":
				uses[i].files = append(uses[i].files, shareUse{v.storage, sub, at, v.options, v.nfs})
			case "secret":
				uses[i].secret = append(uses[i].secret, secretUse{at, v.secrets})
			}
		}
	}

	// The order they start in. A job starts its first container last.
	var order []int
	for i := range all {
		order = append(order, i)
	}
	if n := len(inits); !app && len(containers) > 0 {
		order = append(append(order[:n:n], order[n+1:]...), n)
	}
	own, from, err := docker.ShareVolumes(order, where)
	if err != nil {
		return nil, badVolume("%v.", err)
	}
	for i := range uses {
		uses[i].own, uses[i].from = own[i], from[i]
		for _, j := range from[i] {
			if app && j > len(inits) {
				return nil, badVolume("The containers '%s' and '%s' share a volume, and Nimbus shares one between sidecars only if the app's first container mounts it too.",
					uses[j].name, uses[i].name)
			}
		}
	}
	return uses, nil
}

func goodSubPath(p string) bool {
	return !strings.HasPrefix(p, "/") && path.IsAbs("/"+p) && path.Clean("/"+p) != "/" &&
		!slices.Contains(strings.Split(p, "/"), "..") && !strings.ContainsAny(p, "\\\",:\n\r")
}

// shareOptions are the options of a mount that say how a share is shown. Those
// that say where it is and who asks are not a template's to change.
var shareOptions = []string{"actimeo", "cache", "dir_mode", "file_mode", "gid", "mfsymlinks", "nobrl", "noperm", "noserverino", "nosharesock", "uid", "serverino", "forceuid", "forcegid"}

// badMountOption is the first option Nimbus does not pass on, or "".
func badMountOption(options string) string { return badOption(options, shareOptions) }

func badOption(options string, known []string) string {
	for _, o := range strings.Split(options, ",") {
		o = strings.TrimSpace(o)
		key, value, _ := strings.Cut(o, "=")
		if o != "" && (!slices.Contains(known, key) || strings.ContainsAny(value, "\"\n\r ")) {
			return o
		}
	}
	return ""
}

// checkVolumes checks a template's volumes as it is written: env is the
// environment's id, and resource the app or job.
func (s *Server) checkVolumes(template, resource map[string]any, app bool) *armError {
	props, _ := resource["properties"].(map[string]any)
	uses, aerr := readVolumes(templateVolumes(template, props), toList(template["initContainers"]), toList(template["containers"]), app)
	if aerr != nil {
		return aerr
	}
	_, list := secretList(resource)
	for _, u := range uses {
		for _, f := range u.files {
			id := environmentOf(props) + "/storages/" + f.storage
			if !s.store.Exists(id) {
				return badVolume("The volume of the container '%s' names the storage '%s', which the environment does not have.", u.name, f.storage)
			}
			if f.nfs != (objAt(s.storedBody(id), "properties")["nfsAzureFile"] != nil) {
				return badVolume("The volume of the container '%s' and the storage '%s' are of different kinds: AzureFile is for azureFile and NfsAzureFile for nfsAzureFile.", u.name, f.storage)
			}
		}
		for _, sec := range u.secret {
			for _, ref := range sec.files {
				if !slices.ContainsFunc(list, func(raw any) bool { have, _ := raw.(map[string]any); return str(have["name"]) == ref }) {
					return badVolume("The volume of the container '%s' names the secret '%s', and there is none of that name.", u.name, ref)
				}
			}
		}
	}
	return nil
}

// templateVolumes is a template's volumes. The template that starts one
// execution of a job has none, and its containers mean the job's.
func templateVolumes(template, props map[string]any) any {
	if v := template["volumes"]; v != nil {
		return v
	}
	own, _ := props["template"].(map[string]any)
	return own["volumes"]
}

func environmentOf(props map[string]any) string {
	if id := str(props["environmentId"]); id != "" {
		return id
	}
	return str(props["managedEnvironmentId"])
}

// containerVolumes is readVolumes with every share and secret made into what
// Docker mounts. id is the app's or job's.
func (s *Server) containerVolumes(ctx context.Context, id string, template, props map[string]any, app bool) (uses []volumeUse, mounts [][]docker.Mount, err error) {
	uses, aerr := readVolumes(templateVolumes(template, props), toList(template["initContainers"]), toList(template["containers"]), app)
	if aerr != nil {
		return nil, nil, fmt.Errorf("%s", aerr.Message)
	}
	mounts = make([][]docker.Mount, len(uses))
	for i, u := range uses {
		for _, f := range u.files {
			res, err := s.store.Get(environmentOf(props) + "/storages/" + f.storage)
			if err != nil {
				return nil, nil, fmt.Errorf("the environment has no storage called '%s' any more", f.storage)
			}
			file, _ := appProperties(res)["azureFile"].(map[string]any)
			if nfs, _ := appProperties(res)["nfsAzureFile"].(map[string]any); f.nfs != (nfs != nil) {
				return nil, nil, fmt.Errorf("the storage '%s' is of the other kind of share: AzureFile is for azureFile and NfsAzureFile for nfsAzureFile", f.storage)
			} else if f.nfs {
				m, err := s.mountExport(ctx, str(nfs["shareName"]), f.sub, f.options)
				if err != nil {
					return nil, nil, fmt.Errorf("the storage '%s': %w", f.storage, err)
				}
				m.Path, m.ReadOnly = f.path, eq(str(nfs["accessMode"]), "ReadOnly")
				mounts[i] = append(mounts[i], m)
				continue
			}
			m, err := s.mountShare(ctx, str(file["accountName"]), res.Secrets["accountKey"], str(file["shareName"]), f.sub, f.options)
			if err != nil {
				return nil, nil, fmt.Errorf("the storage '%s': %w", f.storage, err)
			}
			m.Path, m.ReadOnly = f.path, eq(str(file["accessMode"]), "ReadOnly")
			mounts[i] = append(mounts[i], m)
		}
		for _, sec := range u.secret {
			dir, err := s.secretFiles(id, sec.files, s.secretsOf(id))
			if err != nil {
				return nil, nil, err
			}
			mounts[i] = append(mounts[i], docker.Mount{Path: sec.path, Source: dir, ReadOnly: true})
		}
	}
	return uses, mounts, nil
}

// mountShare is a file share as Docker mounts it, at no path yet. What it can
// say is wrong it says, since the kernel says only "permission denied".
func (s *Server) mountShare(ctx context.Context, account, key, share, sub, options string) (docker.Mount, error) {
	o, err := s.smbOptions(account, key, share, options)
	if err != nil {
		return docker.Mount{}, err
	}
	host := s.daemonHost(ctx)
	device := "//" + host + "/" + share
	if sub != "" {
		device += path.Clean("/" + sub)
	}
	return docker.Mount{Options: map[string]string{"type": "cifs", "device": device, "o": "addr=" + host + "," + o}}, nil
}

// smbOptions are the options that the kernel mounts a share with, but for where
// this machine is.
func (s *Server) smbOptions(account, key, share, options string) (string, error) {
	a := s.storage.Store().Account(account)
	switch {
	case a == nil:
		return "", fmt.Errorf("there is no storage account '%s' here", account)
	case !slices.Contains(s.storage.SMB().Secrets(account), key):
		return "", fmt.Errorf("the key it has is not one of the storage account '%s', or the account does not take its keys", account)
	case a.Share(share) == nil:
		return "", fmt.Errorf("the storage account '%s' has no file share '%s'", account, share)
	}
	if aerr := s.openFiles(); aerr != nil {
		return "", errors.New(aerr.Message)
	}
	// Everybody may read and write, as Azure mounts one, unless the options say
	// otherwise: of two of a kind the last counts.
	o := fmt.Sprintf("port=%d,username=%s,password=%s,vers=3.1.1,uid=0,gid=0,file_mode=0777,dir_mode=0777", s.filesPort(), account, key)
	for _, opt := range strings.Split(options, ",") {
		if opt = strings.TrimSpace(opt); opt != "" {
			o += "," + opt
		}
	}
	return o, nil
}

// daemonHost is what Docker calls this machine. Asked once.
func (s *Server) daemonHost(ctx context.Context) string {
	s.dockerHostOnce.Do(func() { s.dockerHost = docker.DaemonHostAddress(context.WithoutCancel(ctx)) })
	return s.dockerHost
}

// secretFiles writes secrets as files and answers the directory. files is
// readVolumes's. A secret with no value here, a Key Vault reference, has no
// file, as it has no variable. The directory is named for what is in it, so a
// container that runs keeps what it started with.
func (s *Server) secretFiles(id string, files map[string]string, secrets map[string]string) (string, error) {
	if files == nil {
		files = map[string]string{}
		for name := range secrets {
			files[name] = name
		}
	}
	content := map[string]string{}
	for file, ref := range files {
		v, ok := secrets[ref]
		if !ok {
			continue
		}
		if !goodFileName(file) { // one that is called for its secret
			return "", fmt.Errorf("the secret '%s' cannot be a file of that name", ref)
		}
		content[file] = v
	}
	raw, _ := json.Marshal(content)
	sum := sha256.Sum256(raw)
	root, err := s.secretRoot(id)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for file, v := range content {
		p := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		// Whoever the container runs as has to read it; the directory they
		// are all under is this user's alone.
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// secretRoot is where an app's or a job's secret files are.
func (s *Server) secretRoot(id string) (string, error) {
	dir, err := s.ownDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "secret-files"), 0o700); err != nil {
		return "", err
	}
	return filepath.Abs(secretDir(dir, id))
}

func secretDir(own, id string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(id)))
	return filepath.Join(own, "secret-files", hex.EncodeToString(sum[:12]))
}

func (s *Server) removeSecretFiles(id string) {
	dir := s.cfg.DataDir
	if dir == "" {
		s.scratchMu.Lock()
		dir = s.scratch
		s.scratchMu.Unlock()
	}
	if dir != "" {
		_ = os.RemoveAll(secretDir(dir, id))
	}
}

// ownDir is where this server keeps files: its data directory, or without one
// a directory of its own that goes when it does.
func (s *Server) ownDir() (string, error) {
	if s.cfg.DataDir != "" {
		return s.cfg.DataDir, nil
	}
	s.scratchMu.Lock()
	defer s.scratchMu.Unlock()
	if s.scratch == "" {
		dir, err := core.ScratchDir("azure")
		if err != nil {
			return "", err
		}
		s.scratch = dir
	}
	return s.scratch, nil
}

// --- the storages of an environment ----------------------------------------

func registerEnvironmentStorage(s *Server) {
	s.registerHook(typeEnvironmentStorage, Hook{
		CreateStatus: 200,
		DeleteStatus: 200,
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props, _ := body["properties"].(map[string]any)
			file, _ := props["azureFile"].(map[string]any)
			for kind := range props {
				if !slices.Contains([]string{"azureFile", "nfsAzureFile", "provisioningState"}, kind) && props[kind] != nil {
					return &armError{400, "FeatureNotImplementedByNimbus", "A storage of the kind " + kind +
						" is not implemented. Nimbus mounts azureFile, over SMB, and nfsAzureFile."}
				}
			}
			if nfs, _ := props["nfsAzureFile"].(map[string]any); nfs != nil {
				server, export := str(nfs["server"]), strings.Split(str(nfs["shareName"]), "/")
				if len(export) != 3 || export[0] != "" || export[1] == "" || export[2] == "" || file != nil {
					return &armError{400, "InvalidRequestParameterWithDetails", "properties.nfsAzureFile.shareName is /account/share, and a storage is of one kind."}
				}
				if host, _, _ := strings.Cut(server, "."); !eq(host, export[1]) {
					return &armError{400, "InvalidRequestParameterWithDetails", "properties.nfsAzureFile.server is the file endpoint of the account in shareName, " + export[1] + ".file..., and not '" + server + "'."}
				}
				if m := str(nfs["accessMode"]); !eq(m, "ReadOnly") && !eq(m, "ReadWrite") {
					return &armError{400, "InvalidRequestParameterWithDetails", "properties.nfsAzureFile.accessMode is ReadOnly or ReadWrite, and not '" + m + "'."}
				}
				delete(props, "provisioningState")
				return nil
			}
			for _, f := range []string{"accountName", "shareName"} {
				if str(file[f]) == "" {
					return &armError{400, "InvalidRequestParameterWithDetails", "properties.azureFile." + f + " is needed."}
				}
			}
			if m := str(file["accessMode"]); !eq(m, "ReadOnly") && !eq(m, "ReadWrite") {
				return &armError{400, "InvalidRequestParameterWithDetails", "properties.azureFile.accessMode is ReadOnly or ReadWrite, and not '" + m + "'."}
			}
			delete(props, "provisioningState")
			return nil
		},
	})
}

// takeStorageKey moves a storage's account key out of the body. A write
// without one keeps the one there is.
func takeStorageKey(body map[string]any, had map[string]string) map[string]string {
	props, _ := body["properties"].(map[string]any)
	file, _ := props["azureFile"].(map[string]any)
	out := map[string]string{"accountKey": had["accountKey"]}
	if k := str(file["accountKey"]); k != "" {
		out["accountKey"] = k
	}
	delete(file, "accountKey")
	return out
}

// --- web and function apps --------------------------------------------------

// siteShares is the shares a site has mounted: its azureStorageAccounts, a
// dictionary under names that nothing else uses.
func siteShares(body map[string]any) map[string]any {
	props, _ := body["properties"].(map[string]any)
	cfg, _ := props["siteConfig"].(map[string]any)
	out, _ := cfg["azureStorageAccounts"].(map[string]any)
	return out
}

// checkSiteShares checks that dictionary. Microsoft's page (App Service,
// configure-connect-to-azure-storage, read 2026-12-27) rules out / and /home.
func checkSiteShares(accounts map[string]any) *armError {
	for name, raw := range accounts {
		a, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		at := str(a["mountPath"])
		switch {
		case !eq(str(a["type"]), "AzureFiles"):
			return &armError{400, "FeatureNotImplementedByNimbus", "The storage mount '" + name + "' is of the type '" + str(a["type"]) +
				"', and Nimbus mounts AzureFiles alone. It is refused rather than accepted and ignored."}
		case !goodMountPath(at) || path.Clean(at) == "/home":
			return &armError{400, "BadRequest", "The storage mount '" + name + "' cannot be at '" + at + "': it needs an absolute path other than / and /home."}
		case str(a["accountName"]) == "" || str(a["shareName"]) == "":
			return &armError{400, "BadRequest", "The storage mount '" + name + "' needs an accountName and a shareName."}
		}
	}
	return nil
}

func (s *Server) siteMounts(ctx context.Context, body map[string]any) ([]docker.Mount, error) {
	var out []docker.Mount
	shares := siteShares(body)
	for _, name := range slices.Sorted(maps.Keys(shares)) { // in one order, to be compared
		a, _ := shares[name].(map[string]any)
		m, err := s.mountShare(ctx, str(a["accountName"]), str(a["accessKey"]), str(a["shareName"]), "", "")
		if err != nil {
			return nil, fmt.Errorf("the storage mount '%s': %w", name, err)
		}
		m.Path = path.Clean(str(a["mountPath"]))
		out = append(out, m)
	}
	return out, nil
}
