# The `nimbus` command

Every command, every flag, and what each one is for.

```
nimbus start                   run the emulator
nimbus restart                 start a Nimbus with --hold-ports again, its ports open
nimbus cert                    where the CA is, and how to trust it
nimbus env azure               environment variables for Terraform and the SDKs
nimbus az register             register Nimbus as a custom cloud for the az CLI
nimbus gcp register            point the gcloud CLI at Nimbus
nimbus gcp kubeconfig CLUSTER  a kubeconfig for a GKE cluster
nimbus gcp install-auth-plugin the gke-gcloud-auth-plugin shim
nimbus ssh INSTANCE            a shell on an instance
nimbus vm list                 the systems a real virtual machine can have
nimbus vm get SYSTEM           download what one needs
nimbus vpn get                 download what a site-to-site VPN needs
nimbus vpn connect VPN         a customer gateway for a VPN connection
nimbus vpn disconnect VPN      take it away again
nimbus plan-view PLAN          show a terraform plan on the graph
nimbus run -- COMMAND          run a command and mark it as one run in the timeline
nimbus can ACTION RESOURCE     ask whether a principal may do something
nimbus version
nimbus help                    this list; also --help and -h
```

`help`, `--help` and `-h` all print that list to stdout and exit 0. An
unrecognised command prints it to stderr and exits 2, so a script can tell
"you asked for help" from "you typed something that is not a command" —
which in PowerShell is the difference between plain text and a red
`NativeCommandError` block.

---

## `nimbus start`

Runs the emulator and the visualizer.

| Flag | Default | Meaning |
|---|---|---|
| `--clouds` | `azure` | which clouds to serve: `azure`, `aws`, `gcp`, comma separated |
| `--persist` | off | save state to disk and leave containers running between restarts |
| `--hold-ports` | off | keep the ports open while Nimbus restarts, so a Terraform apply survives it. Needs `--persist` |
| `--home DIR` | `~/.nimbus` | where certificates and state live |
| `--host NAME` | `localhost` | the hostname clients use to reach Nimbus |
| `--allow-host NAME` | — | other names this machine is reached by, comma separated |
| `--ui-port N` | `4700` | visualizer (http) |
| `--azure-port N` | `4701` | Azure Resource Manager (https) |
| `--aws-port N` | `4702` | AWS (http) |
| `--gcp-port N` | `4703` | Google Cloud (http) |
| `--aws-tls-port N` | `4704` | AWS over https, for the EKS OIDC issuer |
| `--azure-amqp-port N` | `5671` | Service Bus and Event Hubs, AMQP 1.0 over TLS. Open only while a namespace of either exists |
| `--azure-mqtt-port N` | `8883` | Event Grid's MQTT brokers, MQTT 3.1.1 and 5.0 over TLS. Open only while a namespace has one (`topicSpacesConfiguration.state` is `Enabled`) |
| `--azure-postgres-port N` | `5432` | Azure PostgreSQL flexible servers, over TLS. Open only while there is one |
| `--azure-files-port N` | `4706` | Azure file shares, mounted over SMB 3. Open only while there is a share |
| `--azure-nfs-port N` | `4710` | Azure file shares that have NFS, mounted over NFS 4.1. Open only while there is one, and to this computer and its containers only |
| `--internet-address IP` | — | the public address this computer has for the firewalls of Azure storage accounts and key vaults, such as `203.0.113.10`. Without it they keep this computer out only where it calls itself by an address of its network |
| `--azure-http-port N` | `4705` | Azure over http, for the container registry's token realm and the identity endpoint of apps |
| `--blob-index-delay D` | `0` | how long a changed blob tag takes to be found by Find Blobs by Tags, up to `10m`. Azure takes from under a second to ten minutes |
| `--enforce-iam` | off | actually refuse requests the caller's policies do not allow |
| `--principal ID` | — | act as this principal rather than the account root |

```bash
nimbus start --clouds azure,aws,gcp --persist
```

**On `--persist`.** It does two things: writes state under `--home`, and
leaves Docker containers running when Nimbus stops so a restart adopts them
rather than starting a second set. Ports are reused, so a function keeps
answering on the address it had.

**On `--hold-ports`.** The process you start holds the ports and runs Nimbus as
its child. When Nimbus crashes it is started again, and when you type
`nimbus restart` it is changed for a new one; a client that connects meanwhile
waits instead of being refused. azurerm needs that: it gives up on a closed port,
and the apply with it. After five failures in a row the ports are given back.
Ctrl-C ends both. The ports for AMQP, MQTT and PostgreSQL are not held.

**On `--allow-host`.** Nimbus answers a request only when the name in it is one
nobody else can register: `localhost` and everything under it, an IP address, a
`.local` name, the names containers use, and what `--host` says. Any other gets
403 and a line saying so, on every port. Otherwise a web page could have its own
name point to your machine and read and change everything here. The same names say
whose web pages may send a form to Nimbus: one on any other site gets 403, unless
the form is for a container app or web app of yours.

A phone on the same network needs nothing: open `http://192.168.1.70:4700` or
`http://my-mac.local:4700`. A Tailscale name, or one from your own DNS, has to be
said:

```bash
nimbus start --allow-host my-mac.tail1234.ts.net
```

**On `--aws-tls-port`.** AWS itself is served over plain HTTP, because
path-style S3 needs no certificate and no DNS. An EKS cluster's OIDC issuer
cannot live there: `data.tls_certificate`, which every IRSA module uses to
read the issuer's thumbprint, refuses an `http://` url outright. So the
discovery document and the JWKS are served on this second, TLS listener,
and nothing else about AWS moves.

**On `--azure-http-port`.** The mirror image of `--aws-tls-port`. Azure is
served over https, and a container registry's token realm cannot live there:
the realm is fetched by the Docker daemon and by containerd inside a k3s
node, and neither trusts the Nimbus CA — their trust stores are inside
Docker's own VM. So the realm is served on this second, plain-HTTP listener.
So is the endpoint where an app's code gets a token for its managed identity
(`IDENTITY_ENDPOINT`), which is http on Azure too. Nothing else about Azure moves. The URL a registry advertises names
`host.docker.internal` rather than `localhost`, because a host process is
not reachable at `localhost` from inside that VM.

**On `--azure-amqp-port` and `--azure-mqtt-port`.** Service Bus and Event Hubs
clients connect to 5671 and MQTT clients to 8883, so Nimbus listens there, and
only while a namespace needs it: with none, neither port is open. If something
else holds the port, creating the namespace fails with 409 and names it. With
another port, a connection string from `listKeys` carries it, but the Azure SDKs
ignore a port there: tell them to use WebSockets with
`{namespace}.servicebus.nimbus.localhost:4701` as the custom endpoint, which
needs neither port.

**On `--enforce-iam`.** Off by default, and with it off nothing is ever
refused. With it on, an unmapped caller is the account **root**, which in
real AWS carries no policies and can do anything — so examples that know
nothing about IAM keep working, and a denial is something you opt into by
claiming a limited identity. See [IAM.md](IAM.md).

## `nimbus restart`

Starts Nimbus again while its ports stay open, and returns when the new one
answers. Nimbus must have been started with `--persist --hold-ports`. The program
is looked up again, so this is also how a new build takes over: build it to
another name, move the running one aside, move the new one in, and restart.

| Flag | Default | Meaning |
|---|---|---|
| `--ui URL` | `http://localhost:4700` | the running visualizer to ask |

## `nimbus cert`

Prints the path to the CA certificate and the exact command to trust it on
your OS. Creates the CA on first use. See
[INSTALL.md](INSTALL.md#trust-the-certificate).

| Flag | Default | Meaning |
|---|---|---|
| `--home DIR` | `~/.nimbus` | where the certificates live |

## `nimbus env azure`

Prints the environment variables Terraform's azurerm provider and the Azure
SDKs need, in your shell's syntax — `export` on Unix, `$env:` on Windows.

| Flag | Default | Meaning |
|---|---|---|
| `--storage-account NAME` | — | also print a connection string for that account |
| `--azure-port N` | `4701` | the port Nimbus serves Azure on |

```bash
eval "$(./bin/nimbus env azure)"                       # macOS / Linux
./bin/nimbus.exe env azure | Invoke-Expression          # PowerShell
```

With `--storage-account` it fetches the account's real key from the running
server, so Nimbus must be running and the account must exist.

## `nimbus az register`

Registers Nimbus as a custom cloud for the `az` CLI, so `az login` and every
`az` command talk to the emulator instead of Azure.

| Flag | Default | Meaning |
|---|---|---|
| `--run` | off | run the `az` commands instead of only printing them |
| `--name NAME` | `nimbus` | name for the registered cloud |
| `--host NAME` | `localhost` | hostname clients use |
| `--azure-port N` | `4701` | the port Nimbus serves Azure on |
| `--home DIR` | `~/.nimbus` | where the CA lives |

```bash
./bin/nimbus az register --run
az login --service-principal -u 00000000-0000-0000-0000-000000000002 \
  -p nimbus --tenant 00000000-0000-0000-0000-000000000001 --allow-no-subscriptions
```

Three things it handles for you, all of which are easy to get wrong:

- `az cloud register` fetches the metadata document over TLS **immediately**,
  so the CA has to be trusted before that command, not before your first
  `az keyvault` call. `--run` sets `REQUESTS_CA_BUNDLE` on each child process.
- MSAL validates an unknown authority against the real
  `login.microsoftonline.com` before it will use it. Nimbus sets
  `core.instance_discovery=false`, the switch Azure Stack uses.
- `REQUESTS_CA_BUNDLE` **replaces** the trust store rather than adding to it,
  so pointing it at the Nimbus CA alone leaves `az` unable to reach any real
  host — `az bicep install` and `az upgrade` fail with an SSL error that
  blames the network. It writes a **combined** bundle instead,
  `~/.nimbus/certs/nimbus-ca-bundle.pem`, holding the CAs `az` already
  trusted plus ours, and points at that. If no base trust store can be found
  it says so and falls back to the Nimbus CA alone, rather than writing a
  bundle that only looks complete.

To go back to real Azure: `az cloud set -n AzureCloud`.

## `nimbus gcp register`

Prints (or runs) the `gcloud config` commands that point gcloud at Nimbus.

| Flag | Default | Meaning |
|---|---|---|
| `--run` | off | run the commands instead of only printing them |
| `--gcp-port N` | `4703` | the port Nimbus serves GCP on |
| `--host NAME` | `localhost` | hostname clients use |
| `--project ID` | `nimbus-local` | the project to configure |
| `--configuration NAME` | `nimbus` | the gcloud configuration to write |

Warnings about "universe domain" are expected and harmless — see
[GCLOUD.md](GCLOUD.md).

## `nimbus gcp kubeconfig CLUSTER`

Writes a kubeconfig for a GKE cluster that `kubectl` can use directly.

| Flag | Default | Meaning |
|---|---|---|
| `--out PATH` | stdout | write here instead; `-` is stdout |
| `--context NAME` | the cluster's | name for the context |
| `--project ID` | `nimbus-local` | the project the cluster is in |
| `--host NAME` / `--gcp-port N` | `localhost` / `4703` | where Nimbus is |

`gke-gcloud-auth-plugin` cannot work offline — it exists to exchange a Google
OAuth credential, and under `auth/disable_credentials` there is none — so
Nimbus supplies the client side itself. `nimbus gcp install-auth-plugin`
drops a shim if you would rather use `gcloud container clusters
get-credentials`.

## `nimbus ssh INSTANCE`

A shell on a compute instance, by name or id, on any cloud.

| Flag | Default | Meaning |
|---|---|---|
| `--shell NAME` | `sh` | shell to run |
| `--print` | off | print the real `ssh` command for the instance instead of running anything |
| `--host NAME` | `localhost` | where Nimbus is |
| `--ui-port N` | `4700` | the visualizer port it asks for resources |

```bash
nimbus ssh web                                  # interactive shell
nimbus ssh web -- cat /var/log/nimbus-boot.log  # run one command
nimbus ssh web --print                          # ssh -i KEY -p 52011 ec2-user@127.0.0.1
```

**This command is not SSH.** An instance is a container, so it is
`docker exec`, and needs no key. In a [real virtual
machine](CLIENTS.md#a-real-virtual-machine) it is a login as root, and waits while
the machine boots; the machine's own SSH server answers real SSH, with `scp`, a
terminal and forwarding. The name is `ssh` because that is what you
would look for.

**Real SSH works too.** Every instance answers `ssh -i key.pem
user@127.0.0.1 -p PORT` with the real OpenSSH client, on a port of its own
on loopback; `--print` prints the command, and the port and user are in the
instance's body as `nimbusSSHPort` and `nimbusSSHUser`. The server runs on
the host and each session is `docker exec -i` into the instance, so nothing
is installed in the image. Who may log in is the cloud's own rule:

| Cloud | Key | User |
|---|---|---|
| AWS | the instance's key pair, as it was at launch | `ec2-user`, `root`, `ubuntu` or `admin` (an AMI is opaque here, so every name AWS's images use) |
| Azure | `linuxConfiguration.ssh.publicKeys`, read at each login | `osProfile.adminUsername` |
| GCP | each line of the `ssh-keys` metadata, read at each login | the user named on that key's line, and no other |

Publickey only, and sessions run as the image's own user. **There is no
PTY**: a command runs as it would anywhere, and a plain `ssh` at a terminal
gives a line-mode shell (OpenSSH says "PTY allocation request failed" and
carries on) -- so no prompt, no line editing, no `vim`. `ssh -t` is refused
outright, because OpenSSH treats a refused PTY it insisted on as fatal. SFTP,
`scp`, port, agent and X11 forwarding are refused by name. The port is kept
across stop/start and restarts; the host key lives in
`certs/ssh-host-ed25519-key.pem`, so `known_hosts` stays quiet. The key
exchange is post-quantum (`mlkem768x25519-sha256`) with a client that offers
it, so OpenSSH 10 has nothing to warn about.

A command gets no TTY; an interactive shell does. The boot script's output
is at `/var/log/nimbus-boot.log` on every cloud — EC2 calls it user data,
GCE a startup script and Azure custom data, so the file is named after none
of them.

User data is read as cloud-init reads it, on EC2, Azure and GCE's Ubuntu
images (there it is the `user-data` metadata): scripts by their `#!` line,
`#cloud-config` with `bootcmd`, `write_files`, `groups`, `users`,
`ssh_authorized_keys`, `timezone`, `package_update`, `package_upgrade`,
`packages`, `runcmd` and `final_message`, boothooks, archives, MIME messages
and gzip. It runs at the first boot, `bootcmd` at each. Whatever else a
cloud-config asks for is named on the console and left out. A user's SSH keys
are written to its home, but SSH lets in the instance's own key alone.
`/var/log/cloud-init-output.log` and
`/var/lib/cloud/instance/boot-finished` are where scripts look for them.

**The metadata service is not at `169.254.169.254`.** That address is
link-local and a container cannot reach it without root, so Nimbus serves
each instance's metadata on its own port and puts the address in the
environment — which is where every current SDK looks anyway:

```bash
nimbus ssh web -- sh -c 'wget -qO- "$AWS_EC2_METADATA_SERVICE_ENDPOINT/latest/meta-data/instance-id"'
```

GCE's variable is `GCE_METADATA_HOST` and carries no scheme; the plugin
decides, because the two clouds disagree about both. An Azure VM gets
`AZURE_POD_IDENTITY_AUTHORITY_HOST`, which msal and azure-identity read, and
only the managed-identity token path is served there. On all three clouds
an instance with an identity (an instance profile's role, a service
account, a managed identity) reads credentials for it from that endpoint. Reaching for the
real IMDS address by hand gets `connection refused`, which looks like a
broken metadata service and is not one.

Note also that an instance is whatever image the configuration asked for,
and the examples use `alpine`, which has **`wget` but no `curl`**.

## `nimbus vm list`

The systems that an instance can boot as a real virtual machine, and whether each
is on this computer. `--home DIR` is the directory Nimbus was started with.

## `nimbus vm get SYSTEM`

Downloads what a real virtual machine needs: the distribution's own cloud image,
whose checksum it compares with the published one, and QEMU, as a container image
that it builds. It says how large both are first. After it, machines work offline.
What it downloads is for the architecture of Docker's own machine, which on a Mac with
Apple silicon is arm64: `ubuntu-24.04` is there for that one, and the others are refused.
How an instance asks to be one is in [CLIENTS.md](CLIENTS.md#a-real-virtual-machine).

| Flag | Default | Meaning |
|---|---|---|
| `--home DIR` | `~/.nimbus` | the directory Nimbus was started with |
| `--size` | off | say how much would be downloaded, and download nothing |
| `--newer` | off | download the image there is now, though one is here. Machines keep the one they were made from |

```bash
nimbus vm get ubuntu-24.04 --size
nimbus vm get ubuntu-24.04
```

## `nimbus vpn get`

Builds the container image that an AWS site-to-site VPN runs in: strongSwan and BIRD
on Alpine Linux, a download of 13 MB, once. Without it a connection is made and its
tunnels stay down, and it says why.

| Flag | Default | Meaning |
|---|---|---|
| `--size` | off | say how much would be downloaded, and download nothing |

## `nimbus vpn connect VPN-CONNECTION`

Runs the other side of the VPN in a container: the customer's gateway, set up from the
configuration that AWS gives for it, and a computer behind it that answers on port 80.
It needs `nimbus vpn get`.

| Flag | Default | Meaning |
|---|---|---|
| `--range CIDR` | the connection's first static route | the network behind the device |
| `--tunnel 1\|2` | `1` | which of the two tunnels it makes |
| `--host NAME` | `localhost` | the hostname Nimbus is reached at |
| `--aws-port N` | `4702` | Nimbus's AWS port |

```bash
nimbus vpn connect vpn-0123456789abcdef0
nimbus ssh db -- wget -qO- http://192.168.50.10
```

## `nimbus vpn disconnect VPN-CONNECTION`

Takes the other side away again.

## `nimbus plan-view PLAN`

Overlays a `terraform plan` on the graph before you apply it.

| Flag | Default | Meaning |
|---|---|---|
| `--ui URL` | `http://localhost:4700` | the visualizer to send it to |
| `--clear` | off | remove the overlay instead of adding one |

```bash
terraform plan -out=tf.plan && terraform show -json tf.plan > plan.json
nimbus plan-view plan.json
```

## `nimbus run -- COMMAND`

Runs a command and tells Nimbus when it begins and ends, so the timeline has
exactly one run for it.

Without it a run is a guess: events less than 30 seconds apart belong
together. Two applies a few seconds apart merge, and one with a long silence
in it splits.

| Flag | Default | Meaning |
|---|---|---|
| `--name NAME` | the command and its next word | what the timeline and the activity feed call the run |
| `--ui URL` | `http://localhost:4700` | the running visualizer to tell |

```bash
nimbus run -- terraform apply
nimbus run --name "first try" -- terraform apply -auto-approve
```

The command keeps the terminal, its input and output, and Ctrl-C, and
`nimbus run` exits with its status (128 plus the signal, if one ended it). A
run is listed even when it changed nothing, which is what a plan or a failed
apply looks like.

**If Nimbus is not running, the command is not run**, and the exit status is 1.

The default name is the command and the word after it, unless that word starts
with `-` or holds `=`, `:`, `@` or a slash. It goes no further, because it is
kept in the journal and a command line may hold a password. `--name` says more.

Two wrapped commands at the same time are one run with both names: nothing
says whose request is whose. If the wrapper itself is killed (`kill -9`), its
run has no end, and the 30-second rule decides where it stops.

## `nimbus can ACTION RESOURCE`

Asks whether the current principal may do something, and explains why. It
queries the running server's `/api/authz`, so the answer comes from the same
evaluator that enforces — it cannot drift from the behaviour.

| Flag | Default | Meaning |
|---|---|---|
| `--principal ID` | the server's | ask as this principal instead |
| `--ui URL` | `http://localhost:4700` | the running visualizer to ask |
| `--quiet` | off | print nothing; the exit status is the answer |

```bash
nimbus can s3:GetObject arn:aws:s3:::nimbus-data/readme.txt
nimbus can Microsoft.KeyVault/vaults/secrets/getSecret /subscriptions/.../vaults/kv
```

## `nimbus gcp install-auth-plugin`

Installs a `gke-gcloud-auth-plugin` shim, so `gcloud container clusters
get-credentials` and any kubeconfig that names the plugin work against
Nimbus.

| Flag | Default | Meaning |
|---|---|---|
| `--dir PATH` | `~/.nimbus/bin` | where to write the shim |

```bash
nimbus gcp install-auth-plugin
nimbus gcp install-auth-plugin --dir ~/bin    # somewhere already on PATH
```

The directory must be on your `PATH` for `kubectl` to find the shim; the
command prints the line to add. The shim is a few lines of shell that
`exec`s `nimbus gcp auth-token`, naming the Nimbus binary by absolute
path — so upgrading Nimbus in place keeps working, and moving it does
not.

**It is safe on a machine that also talks to real GKE.** The cluster
being authenticated arrives in `KUBERNETES_EXEC_INFO`, so the shim
answers only for clusters on this machine and `exec`s the real
`gke-gcloud-auth-plugin` for anything else. If a cluster is not a Nimbus
one and no real plugin is installed, it says so rather than failing
obscurely.

Prefer `nimbus gcp kubeconfig CLUSTER` if you only want to talk to a
cluster: it writes a kubeconfig that needs no plugin at all. This command
is for the case where something else — a tool, a script, an existing
kubeconfig — insists on the real plugin's name.

See `nimbus gcp auth-token` below for what the shim calls and why the
real plugin cannot work here.

## `nimbus gcp auth-token`

Not for you to run. It is what the shim installed by
`nimbus gcp install-auth-plugin` calls: it answers the Kubernetes
ExecCredential protocol, reading `KUBERNETES_EXEC_INFO` so it only answers
for clusters on this machine.

It exists because `gke-gcloud-auth-plugin` cannot work offline — it swaps a
Google OAuth credential for a Kubernetes token, and with
`auth/disable_credentials` there is no credential to swap.

## `nimbus version`

Prints the version. `--version` and `-v` work too. Exits 0.

## `nimbus help`

Prints the command list. `--help` and `-h` do the same.

| Where it goes | Exit code | When |
|---|---|---|
| stdout | 0 | you asked for help |
| stderr | 2 | you typed something that is not a command |

The split is deliberate, and it matters most in PowerShell, where writing
to stderr is the difference between plain text and a red
`NativeCommandError` block — so a script can tell a help request from a
typo without parsing anything.

Each command takes `--help` of its own, which prints that command's flags
and exits 0.
