# Handoff: the rest of the large shortcomings (2026-12-28)

Branch `nimbus-finish`, from main d2a4c66. Not merged: Bryan approves that.

## Shortcomings tracker

**Total: 16 Known limits** (17 when the job began). Numbers are those of
`docs/SHORTCOMINGS.md`.

**Recommended next**: nothing. No study design needs one of these.

**Small, or waiting for somebody else**

- 1. All three: the role catalogues are curated. Small, whenever a provider
  revises one (`tools/iamcheck`).
- 7. AWS: ten EKS access policies whose permissions AWS does not print. Small,
  when it does.

**Large, a decision**

- 2. All three: an instance is a container. Large, with downloads. See below.
- 3. Mostly Azure: network security groups and Azure's VMs are not filtered.
  Medium; `internal/engines/cloudnet` exists and does it for EC2, GCE and Lambda.
  Beside it, small each: an instance reached at its public address or by its
  private DNS name.
- 16. Azure: AKS mounting a file share. Medium, with a download (the driver's
  image). NFS shares: large.

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- Azure: file shares are mounted, over SMB 3 written on the standard library. Large.
- AWS and Google: security groups, network ACLs and firewall rules decide who
  reaches whom. Large.
- AWS and Google: a Lambda in a VPC, and the pods of a private cluster, have the
  way out their network gives them. Medium.
- Azure: deployment stacks and deny assignments, and the four condition
  attributes. Medium.
- All three: user data is read as cloud-init reads it. Medium.
- AWS: a VPC's default security group, reserved Google addresses. Small.
- Found on the way and fixed: secrets that plain reads gave (a site's settings
  and connection strings, a VM's custom data and password, a template's secure
  parameters), Bicep modules that landed in the wrong group, and the rest of the
  CHANGELOG's list.

## Decision: real virtual machines

Everything that needs no download is done. What is left needs QEMU in an image
(Alpine's package is about 8 MB, and what it depends on) and a disk image for
each system (Ubuntu minimal 245 MB, Debian 12 349 MB). It would bring a kernel,
systemd and block devices. Boot is seconds, each machine holds its memory, and
most Macs would not run it. Recommended: leave it, unless a design needs one of
those. If it is built, as a choice per instance and never the default.

## To check before a merge

- CI on the last commit, the Mac job included. A Mac job that is cancelled with
  no steps is only the queue: `gh run rerun <id> --failed`.
- `docs/MAP-LIVE-TEST.md`, as before any release.
- The race check runs on CI's Linux leg alone: WSL here ran out of memory since
  it started and ends every session until WSL is restarted.
