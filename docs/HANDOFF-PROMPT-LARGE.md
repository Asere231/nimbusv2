# Handoff: the large shortcomings (2026-12-27)

Branch `nimbus-large`, from main b9c4635. Not merged: Bryan approves that.

## Shortcomings tracker

**Total: 17 Known limits** (20 when the job began). Numbers are those of
`docs/SHORTCOMINGS.md`.

**Recommended next**

- 17. Azure: a file share cannot be mounted. Large. Needs the decision below.

**Small, or waiting for somebody else**

- 1. All three: the role catalogues are curated. Small, whenever a provider
  revises one. Read again 2026-12-27 with `tools/iamcheck`: 0 differences.
- 7. AWS: ten EKS access policies whose permissions AWS does not print.
  Small, when it does. Read again 2026-12-27: it does not.

**Large, a decision**

- 2. All three: an instance is a container. Large, with downloads. Evidence below.
- 3. AWS and Google: only the way to the internet is decided. Large, and only
  worth it for a design that keeps instances apart.
- 15. Azure: deny assignments and four condition attributes. Medium.

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- Azure: an apply survives a restart (`--hold-ports`). Medium.
- AWS: EKS nodes are EC2 instances, and node access entries decide. Medium.
- AWS: MFA, access keys, groups, several accounts, Organizations, service
  control policies, cross-account access. Large.
- Google and AWS: NAT gateways, Cloud NATs and public addresses decide who
  reaches the internet. Medium.
- All three: an instance's type limits its CPUs and memory. Small.
- Found on the way and fixed: closed accounts that still answered, an EC2
  launch that lost its subnet, a plan that never settled without user data,
  half the memory in `DescribeInstanceTypes`, no `ModifyInstanceAttribute`.

**Listed, not built**

- AWS: a Lambda in a VPC, and an EKS node in a private subnet, keep their way
  out. Google: so do GKE's private nodes. Medium; the engine part exists.

## Decision 1: mounting an Azure file share

Measured on this computer (Docker Desktop, kernel 6.18, 2026-12-27): the kernel
containers run on has the cifs and nfs4 clients. `docker volume create -o
type=cifs -o o=addr=...,port=4871` made it send an SMB 3.1.1 Negotiate to a
listener on this PC, and `type=nfs4` an NFS call to another. Nothing was
downloaded and the app's own container needs no privilege. Not known: whether
GitHub's Linux runners have the cifs module.

| | What | Size | Rule | Leaves out |
|---|---|---|---|---|
| A | An SMB 3.1.1 server in `internal/smb`, over the files REST serves | about 3,000 lines and as many of tests; the module has no MD4, so 60 lines of that | kept | Kerberos, oplocks, encryption |
| B | An NFS 4.1 server | about 2,500 lines | kept | Azure has NFS on premium shares only |
| C | Samba in a container, files copied both ways | small, plus an image of some 60 MB | kept, a download | the two sides can disagree |
| D | A third-party Go SMB library | medium | **dropped** | |

Recommended: A, in a job of its own. It serves Container Apps, web apps and AKS,
which all use SMB by default. The rule does not need to go.

## Decision 2: real virtual machines

Measured: `/dev/kvm` is there in a privileged container on this PC, with
`/dev/net/tun` and nested virtualization. Needed: QEMU in an image (Alpine's
package is 8 MB before what it depends on) and a disk image for each system
(Ubuntu minimal 245 MB, Debian 12 349 MB). Boot is seconds and not half a
second, each machine holds its memory, and most Macs would not run it.

It would bring a kernel, systemd, cloud-init and block devices. Recommended:
leave it, unless a design needs one of those. If it is built, as a choice per
instance (`nimbus:image = vm:...`) and never the default.

## To check before a merge

CI on the last commit (the run on the NAT commit, 52188219180, was green on
every job, the new NAT steps on Linux included). Then `docs/MAP-LIVE-TEST.md` as before any release.
