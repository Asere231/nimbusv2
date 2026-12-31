# Handoff: the actionable ones (2026-12-29)

Merged to main as a44b0f6 on 2026-12-29. The tracker goes on in
[HANDOFF-PROMPT-MORE-SYSTEMS.md](HANDOFF-PROMPT-MORE-SYSTEMS.md).

## Shortcomings tracker

**Total: 16 Known limits**, as when the job began: two are smaller, and none is gone.
Numbers are those of `docs/SHORTCOMINGS.md`.

**Recommended next**

- 2. All three: another system for a virtual machine. Small each, and each a download
  that Bryan has to allow. The sizes were asked of the servers on 2026-12-29:

  | system | bytes |
  |---|---|
  | openSUSE Leap 15.6 | 276,980,736 |
  | Debian 11 | 288,358,400 |
  | Debian 13 | 341,835,776 |
  | Ubuntu 26.04 minimal | 403,728,896 |
  | Rocky Linux 10 | 568,000,512 |
  | AlmaLinux 9 | 584,974,336 |
  | Rocky Linux 9 | 649,199,616 |
  | Amazon Linux 2023 | 1,673,723,904 |

  Debian 13 and Ubuntu 26.04 are closest to what works. The Red Hat family has other
  package and network tools, so those are medium.

**Small, or waiting for somebody else**

- 1. All three: the role catalogues are curated. Small, whenever `tools/iamcheck`
  reports a revision.
- 7. AWS: twelve EKS access policies that AWS does not print in full. Small, when it does.
- 3. All three: what a network cannot do here. A VPN to a device outside needs the device;
  the firewalls of storage accounts and key vaults need the caller's address, which Docker
  Desktop hides; `dig` and private DNS zones need a name server. Medium each, if a design
  needs one.
- 16. Azure: a file share knows a key and no person. Large. A Kerberos realm of Nimbus's
  own is possible and can be proved only with a client: Ubuntu's packages, 26,886,408
  bytes in WSL, which Bryan would have to allow.

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- AWS, Azure, Google: EBS volumes, managed disks and persistent disks are real disks of an
  instance that is a virtual machine. Examples `aws-ebs`, `azure-disk`, `gcp-disk`.
- All three: instances of one network find each other by name.
- Azure: a write asks for permission on what it uses in another scope.
- Azure: a storage account that asks for a share that knows people is refused. The setting
  was stored and did nothing.
- Found by the reviews and fixed: a volume called `/dev/sdb` that could be another one, an
  Azure disk deleted while a machine was getting it, a machine from an older Nimbus that
  no write could change, machines on Docker before 26, a read-only disk said to be larger,
  a name taken from another machine, an instance that held up everybody's rules, two device names
  for one place, a Google create that did not ask for `compute.disks.create`, and a disk update
  that could write what it was not checked for.

## To check before a merge

- CI on the last commit. Its race check is the only one of this job: WSL on the Windows PC ran out of
  memory once and has to be restarted before `test/windows/race.sh` runs there.
- `docs/MAP-LIVE-TEST.md`, before a release. Only the rows of the disks were made again.
