# Handoff: the last large shortcomings (2026-12-28)

Branch `nimbus-last-large`, from main 968ebd9. Not merged: Bryan approves that.

## Shortcomings tracker

**Total: 16 Known limits**, as when the job began: three of them were large, and
what is left of each is listed below. Numbers are those of `docs/SHORTCOMINGS.md`.

**Recommended next**: nothing. No study design needs one of these.

**Small, or waiting for somebody else**

- 1. All three: the role catalogues are curated. Read again on 2026-12-28 with
  `tools/iamcheck`: 0 differences. Small, whenever a provider revises one.
- 2. All three: a virtual machine is Ubuntu 24.04 on x86-64 only. Another system
  is a download of 200 to 400 MB and Bryan's decision. Small for each.
- 3. All three: VPNs, AWS's and Google's peerings, an instance's public address or
  name, and filtering of services. Small to medium each, when a design needs one.
- 7. AWS: the EKS access policies whose permissions AWS does not print. Read again
  on 2026-12-28: still not printed. Small, when it does.
- 16. Azure: Windows permissions on a share, and an NFS share over REST. Medium.

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- Azure: network security groups, routes and peerings decide who reaches a virtual
  machine. Large. Example `azure-nsg`.
- Azure: AKS mounts file shares, over SMB and over NFS 4.1. Large. Example:
  `examples/terraform/azure-aks/files.yaml`.
- All three: an instance can be a real virtual machine. Large.
  `nimbus vm get ubuntu-24.04`, then a tag; see CLIENTS.md.
- Found on the way and fixed: a cluster that could delete another resource group,
  a VPC without a main route table, `ReplaceRouteTableAssociation`, EC2 instances
  that the page called modelled, and the rest of the CHANGELOG's list.

## What a virtual machine was measured to be

On Bryan's Windows laptop, with KVM through Docker Desktop: 11 s to boot, 2 to 6 s to
shut down, some 590 MB for a machine of 2 GB. Downloaded once: 244,645,888 bytes for
Ubuntu's image and 30,399,122 for QEMU's packages. Emulated, where there is no KVM,
the same boot took some six times as long. A Mac with Apple silicon runs none.

## To check before a merge

- CI on the last commit. Two parts of it are new in this job: `virtual-machine`,
  and the file share step of `aks`. A Mac job that is cancelled with no steps is
  only the queue: `gh run rerun <id> --failed`.
- `docs/MAP-LIVE-TEST.md`, as before any release.
