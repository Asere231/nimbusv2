# Pointing real clients at Nimbus

Nimbus is only useful if the tools you already use talk to it. Nothing here
is a Nimbus-specific SDK — these are the ordinary endpoint-override settings
every cloud client has.

- [Azure](#azure) — Terraform, `az`, the SDKs
- [AWS](#aws) — Terraform, `aws`, the SDKs
- [Google Cloud](#google-cloud) — Terraform, `gcloud`
- [Kubernetes](#kubernetes)
- [What the identifiers are](#what-the-identifiers-are)

Start Nimbus first: `nimbus start --clouds azure,aws,gcp`.

---

## Azure

Azure is the one cloud that requires **HTTPS**, so trust the CA first
([INSTALL.md](INSTALL.md#trust-the-certificate)).

### Terraform

```hcl
provider "azurerm" {
  features {}

  metadata_host   = "localhost:4701"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000001"
  client_id       = "00000000-0000-0000-0000-000000000002"
  client_secret   = "nimbus"

  resource_provider_registrations = "none"
}
```

`metadata_host` is the whole mechanism: the provider fetches a metadata
document from it and learns every other endpoint — ARM, the login authority,
the storage and Key Vault DNS suffixes — from that one setting.

#### Function apps: vendor your dependencies first

`azurerm_linux_function_app` works, including `zip_deploy_file`, with one
thing you have to do yourself:

```bash
pip install --target handler/.python_packages/lib/site-packages \
  -r handler/requirements.txt
terraform apply
```

The Functions host image ships the host and the Python worker but **not
the `azure-functions` package**. Real Azure installs your
`requirements.txt` at deploy time with a remote build, and that needs the
network — which Nimbus will not use. So the dependencies travel in the
zip, in `.python_packages/lib/site-packages`, which is where the image's
own `PYTHONPATH` already points.

Nimbus refuses a deploy without them:

```
Error: MissingDependencies: this function app has no vendored
dependencies, so every invocation would fail on `import azure.functions`.
```

That is deliberate. Such an app cannot serve a single call, and failing at
`terraform apply` — where you are looking — beats failing later at the
first invocation, in a place that mentions neither the deployment nor the
fix.

Two more things to know. Python **3.11** is the only runtime so far
(`application_stack { python_version = "3.11" }`); another stack is
refused by name, because each one is its own 1.5 GB host image. And the
deploy **rebuilds an image**, so it takes a few seconds rather than being
instant — the host finds no functions in a bind mount, which is why.

Pre-pull the host image once while online, or the first apply spends its
time downloading 1.5 GB:

```bash
docker pull mcr.microsoft.com/azure-functions/python:4-python3.11
```

### The `az` CLI

```bash
nimbus az register --run
az login --service-principal -u 00000000-0000-0000-0000-000000000002 \
  -p nimbus --tenant 00000000-0000-0000-0000-000000000001 --allow-no-subscriptions
```

Then `az group list`, `az storage blob upload`, `az keyvault secret show` and
the rest work normally. `az cloud set -n AzureCloud` switches back.

### The SDKs

```bash
eval "$(nimbus env azure)"                    # macOS / Linux
nimbus env azure | Invoke-Expression          # PowerShell
```

For the storage data plane, a connection string spells out every endpoint so
no client has to guess the port:

```bash
eval "$(nimbus env azure --storage-account mystorageaccount)"
# exports AZURE_STORAGE_CONNECTION_STRING
```

### Storage and Key Vault addresses

Data planes are addressed by hostname, as in real Azure, and those names
resolve to loopback with nothing installed — no hosts file, no DNS server:

```
https://{account}.blob.core.nimbus.localhost:4701/
https://{vault}.vault.nimbus.localhost:4701/
https://{app}.{envlabel}.{region}.containerapps.nimbus.localhost:4701/
```

The suffix carries the port, which real Azure's never does — binding 443
would need root.

A storage account's hostname has `core` in it as Azure's own does, because the
Azure CLI and its libraries read the account's name from in front of it. Until
2026-12-27 it was `{account}.blob.storage.nimbus.localhost`. That name still
works, and a lab kept with `--persist` from before goes on using it, so
Terraform sees no change.

### An app's managed identity

A web app, a function app, a container app or a job with an `identity` gets
`IDENTITY_ENDPOINT` and `IDENTITY_HEADER`, as on Azure, and
`DefaultAzureCredential` and `ManagedIdentityCredential` find them by
themselves. With `--enforce-iam` the roles of that identity decide what the code
may do. An app started before it had an identity is started again when it gets
one. `examples/terraform/azure-secret-rotation` uses it: a function that renews
a vault's secret before it ends.

A container app's `command` replaces the image's **ENTRYPOINT** and its
`args` replace the image's **CMD**, as Microsoft's containers page defines
them ("Equivalent to Docker's entrypoint field",
learn.microsoft.com/en-us/azure/container-apps/containers, read
2026-12-11); `args` alone keeps the image's entrypoint. Cloud Run services
and both clouds' sidecars behave the same way.

A container app's console lands in the Log Analytics workspace its
environment names, in the table Microsoft documents,
`ContainerAppConsoleLogs_CL`. `ContainerAppConsoleLogs` is accepted as an
alias for it, the name Nimbus used before.

Container Apps jobs run to an end, by hand or on a cron schedule in UTC:

```bash
az containerapp job start -n report -g rg-nimbus-app
```

```bash
az containerapp job execution list -n report -g rg-nimbus-app -o table
```

An execution's output is in the same table, under a `ContainerGroupName_s`
that starts with the execution's name. A failed execution says why in
`nimbusError`, which `az containerapp job execution show` does not print and
`az rest` does. The containers of the newest one are kept for `docker logs`.
`az` takes a word beginning with a dash in `--args` for an option of its own,
so `--args "-c" "..."` fails; give such a command with Terraform or `az rest`.

### A file share, mounted

A share can be mounted as well as reached over REST; both see the same files.
Azure's port for it is 445, which the computer's own file sharing has on
Windows, so Nimbus uses 4706 (`--azure-files-port`). The user is the storage
account and the password one of its keys.

- **Container Apps and jobs**: `az containerapp env storage set` or
  `azurerm_container_app_environment_storage`, then a volume of the type
  `AzureFile` in the template. `examples/terraform/azure-containerapp` does it.
  `EmptyDir` and `Secret` volumes work too, and init containers run.
- **Web and function apps**: `az webapp config storage-account add
  --storage-type AzureFiles`, or `storage_account` in Terraform.
- **Any container of your own**, through Docker:

```bash
docker volume create -o type=cifs -o device=//host.docker.internal/docs -o "o=addr=host.docker.internal,port=4706,username=ACCOUNT,password=KEY,vers=3.1.1" docs
```

- **Linux itself**: `mount -t cifs //localhost/docs /mnt/docs -o
  port=4706,username=ACCOUNT,password=KEY,vers=3.1.1`.
- **Pods on AKS**: a claim with the class `azurefile-csi` (or `azurefile`, or
  their premium forms), a volume by hand, or `azureFile` in the pod. Nimbus is
  the driver, `file.csi.azure.com`. `examples/terraform/azure-aks/files.yaml`
  does it.
- **Windows 11 24H2 or newer**, whose own client takes a port:
  `net use \\localhost\docs /tcpport:4706 /user:ACCOUNT KEY`.

**Over NFS 4.1.** A share made with `enabledProtocols` `NFS`, in a premium
account of the kind `FileStorage` with secure transfer off
(`https_traffic_only_enabled = false`), as on Azure. It has owners, modes and
symbolic links, `rootSquash` decides who root is, and there is no key: who can
reach the port may mount it, and Nimbus answers this computer and its containers
only. In AKS it is a class with `protocol: nfs`; in Container Apps a storage with
`nfsAzureFile` and a volume of the type `NfsAzureFile`. By hand, on Linux:

```bash
mount -t nfs4 -o vers=4.1,port=4710 localhost:/ACCOUNT/SHARE /mnt/share
```

**As a user of a domain.** An account with `azure_files_authentication` of the type `AD`
takes a Kerberos ticket too, from your own Active Directory domain:

```bash
smbclient //stcorp.file.core.nimbus.localhost/docs -p 4706 --use-kerberos=required -m SMB3
```

The domain needs an object for the account, a computer say, with the service name
`cifs/{account}.file.core.nimbus.localhost`, AES as its encryption type
(`msDS-SupportedEncryptionTypes` 24) and one of the account's Kerberos keys as its password:
`az storage account keys renew --key primary --key-type kerb` makes `kerb1`, and
`keys list --expand-key-type kerb` shows it. The default share permission is the most any
of them may do, and each file's Windows permissions decide the rest.
`examples/terraform/azure-files-ad` has a domain controller in a container and does all of it.

**Windows permissions** are kept with each file and handed down to what is made in
a directory: `icacls`, Explorer's Security tab, `robocopy /COPY:DATS` and the SDK's
`file_permission` all see the same ones. As on Azure, they keep nobody out who
mounts with the account's key. The files of an NFS share answer REST too, with
`x-ms-mode`, `x-ms-owner`, `x-ms-group` and links.

A file somebody has open cannot be deleted or replaced over REST (409
`SharingViolation`), and one with a lease cannot be written through a mount.

## AWS

Plain HTTP, no certificate. Credentials are accepted on shape alone;
signatures are never verified, so any values will do.

### Terraform

```hcl
provider "aws" {
  region     = "us-east-1"
  access_key = "nimbus"
  secret_key = "nimbus"

  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true

  s3_use_path_style = true

  endpoints {
    sts = "http://localhost:4702"
    iam = "http://localhost:4702"
    ec2 = "http://localhost:4702"
    s3  = "http://localhost:4702"
    # ...and any other service you use
  }
}
```

`s3_use_path_style` matters: it is why AWS needs no TLS here. Path-style
means no `bucket.host` name, so no certificate and no DNS.

### The `aws` CLI

```bash
export AWS_ACCESS_KEY_ID=nimbus
export AWS_SECRET_ACCESS_KEY=nimbus
export AWS_DEFAULT_REGION=us-east-1
export AWS_ENDPOINT_URL=http://localhost:4702

aws sts get-caller-identity
aws s3 ls s3://my-bucket
aws ec2 describe-vpcs
```

`AWS_ENDPOINT_URL` is read by every current SDK and CLI version. For older
ones, pass `--endpoint-url http://localhost:4702` per command. **For SQS, aws-cli
v1 ignores `AWS_ENDPOINT_URL`** and sends the call to the real AWS (measured with
1.40.33, where AWS answers `InvalidClientTokenId`), so `aws sqs` always needs
`--endpoint-url`. For `aws s3`,
path-style addressing needs `addressing_style = path` in your config.

**aws-cli v1 and v2 differ** in two places that matter. `--payload` has no
common inline spelling — use `--payload fileb://file.json`, which means "these
bytes, verbatim" to both. And v2 wraps request bodies in `aws-chunked`
framing, which Nimbus decodes.

### A bucket's website

`http://{bucket}.s3-website.nimbus.localhost:4702`, over HTTP as in AWS, with
nothing to install. Terraform's `website_endpoint` is made by the provider and
names the real AWS host, `{bucket}.s3-website-us-east-1.amazonaws.com`: do not
open it. Under `--enforce-iam` a bucket policy or an ACL has to make
its pages public.

### Your own code

Nothing special. Set `AWS_ENDPOINT_URL` and an SDK written against real AWS
works unchanged — including code running **inside** a Nimbus Lambda, where
the variable is set for you (pointing at `host.docker.internal`, because
inside a container `localhost` is the container). So are
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN`: the
function's execution role's temporary credentials, as in real Lambda, so
with `--enforce-iam` the handler may do what its role allows and nothing
more. A role that does not exist, or that does not trust
`lambda.amazonaws.com`, gives the handler a key that every call refuses.

## Google Cloud

Plain HTTP, no certificate, no credentials.

### Terraform

```hcl
provider "google" {
  project = "nimbus-local"
  region  = "us-central1"
  zone    = "us-central1-a"

  compute_custom_endpoint              = "http://localhost:4703/compute/v1/"
  storage_custom_endpoint              = "http://localhost:4703/storage/v1/"
  iam_custom_endpoint                  = "http://localhost:4703/"
  container_custom_endpoint            = "http://localhost:4703/"
  cloud_resource_manager_custom_endpoint = "http://localhost:4703/"
}
```

[RESOURCES.md](RESOURCES.md#endpoint-overrides) lists the rest: Pub/Sub, Cloud
Run, Cloud Functions, Cloud KMS and workload identity pools.

**The version belongs to the client, not the service.** `compute` and
`storage` carry `/v1/` because the provider does not append it; `iam`,
`container` and `cloudresourcemanager` are the bare origin because it does.
Getting this wrong produces `/v1/v1/projects/...`.

### `gcloud`

```bash
nimbus gcp register --run
```

Full command list and caveats in [GCLOUD.md](GCLOUD.md). On Windows in Git
Bash, run `gcloud.cmd` rather than `gcloud`.

## A real virtual machine

An EC2, Azure or Compute Engine instance is a container. One that asks for it is a
real machine instead, with its own kernel,
systemd, cloud-init and SSH server. Download what that needs once (275 MB for Ubuntu
24.04; `--size` says it for each and downloads nothing):

```bash
nimbus vm get ubuntu-24.04
```

The others are `ubuntu-26.04`, `ubuntu-22.04`, `debian-13`, `debian-12`, `debian-11`, `rocky-10`,
`rocky-9`, `almalinux-9`, `amazonlinux-2023` and `opensuse-leap-15.6`. Then say it on the instance. `true`
takes the system that the image stands for, and a name such as `debian-12` names it:

| Cloud | Where | |
|---|---|---|
| AWS | a tag | `nimbus:vm = "true"` |
| Azure | a tag | `nimbus-vm = "true"`, with an image of one of them |
| Google | a metadata key | `nimbus-vm = "true"`, with an image of one of them |

- **It is in the same network.** Security groups, NSGs and firewall rules decide what
  reaches it, and it reaches containers, as one of them.
- **Metadata is at `169.254.169.254`**, where a container has it at another address.
- **Its user data is the real cloud-init's.** On Google the startup script runs at
  each boot, as the metadata has it then.
- **Its type decides its CPUs and memory**, and it shows them. It never has more than
  three quarters of Docker's memory.
- **`poweroff` in it stops the instance**, as on each cloud.
- **Who logs in**: `ubuntu`, `admin` on Debian, `rocky` on Rocky or `ec2-user` on the others, with the key pair on AWS, `adminUsername` on Azure, and
  the users of `ssh-keys` on Google. `nimbus ssh NAME` needs no key.

It boots in about 11 seconds, and on a Mac with Apple silicon, where only `ubuntu-24.04` is to be
had and is emulated, in one to two minutes. Where it cannot be a machine, it is a container, and
the instance's `nimbusMachine` says why; `docker logs` has its console. What it
cannot do is in [LIMITATIONS.md](LIMITATIONS.md).

## Kubernetes

Clusters are real k3s in Docker, so `kubectl` works against them normally.

```bash
# EKS
aws eks update-kubeconfig --name mycluster --kubeconfig ./kubeconfig
KUBECONFIG=./kubeconfig kubectl get nodes

# GKE
nimbus gcp kubeconfig mycluster --out ./kubeconfig
KUBECONFIG=./kubeconfig kubectl get nodes

# AKS
az aks get-credentials --resource-group rg --name mycluster --file ./kubeconfig
```

An AKS cluster created with Azure RBAC (`--enable-aad
--enable-azure-rbac`) on a Nimbus started with `--enforce-iam` hands its
users a kubelogin login rather than a certificate, as real AKS does.
Without kubelogin, pass a token yourself; the audience is the AKS server
application:

```bash
TOKEN=$(az account get-access-token --resource 6dae42f8-4368-4678-94ff-3960e28e3630 --query accessToken -o tsv)
kubectl --kubeconfig ./kubeconfig --token "$TOKEN" get pods
```

The principal is the one `az` is signed in as, and what it may do is its
Azure Kubernetes Service RBAC role at the cluster or at
`{cluster}/namespaces/{ns}`. `--admin` still returns the certificate.

EKS authenticates through a **token authentication webhook**, the same
mechanism real EKS uses — `aws eks get-token` builds its bearer token
entirely client-side, so nothing else could work. The `aws` CLI must be on
your PATH and its credentials set in the shell running `kubectl`, because
the kubeconfig shells out to it on every call. Do not keep
`AWS_ENDPOINT_URL` set in the shell running `kubectl`: `aws eks get-token`
presigns its token for that endpoint, the cluster's token webhook refuses a
token not addressed to STS, and `kubectl` reports only
`error: You must be logged in to the server (Unauthorized)`; use
`env -u AWS_ENDPOINT_URL kubectl …`.

## What the identifiers are

Fixed, so examples and documentation can name them.

| Cloud | Thing | Value |
|---|---|---|
| Azure | subscription | `00000000-0000-0000-0000-000000000000` |
| Azure | tenant | `00000000-0000-0000-0000-000000000001` |
| Azure | client / app | `00000000-0000-0000-0000-000000000002` |
| Azure | client secret | `nimbus` |
| AWS | account | `000000000000` |
| AWS | credentials | anything |
| GCP | project | `nimbus-local` |

Nimbus **checks only what it issued itself**. An AWS request signature is never
verified, and an Azure token is not proof of who sent it. What Nimbus holds the
key to is verified: a storage account's Shared Key and SAS, a GCP
service-account key, a cluster's service-account token. A credential past its
own expiry is refused everywhere. Identity is still read from the credential,
because `--enforce-iam` needs to know who you are claiming to be — see
[IAM.md](IAM.md).
