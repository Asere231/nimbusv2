# Handoff: the remainders (2026-12-28)

Branch `nimbus-remainders`, from main 30c2eeb. Not merged: Bryan approves that.

## Shortcomings tracker

**Total: 16 Known limits**, as when the job began. What is left of the five that the
job was about is smaller, and is listed below with its evidence. Numbers are those of
`docs/SHORTCOMINGS.md`.

**Small, or waiting for somebody else**

- 2. All three: a virtual machine is one of three systems on x86-64. Another is a
  download of 200 to 400 MB and Bryan's decision. Small for each.
- 1. All three: the role catalogues are curated. `tools/iamcheck` read every page
  again: 0 differences. Small, whenever a provider revises one.
- 7. AWS: twelve EKS access policies whose permissions AWS does not print. Read
  again: still not printed. Small, when it does.
- 3. All three: what a network cannot do here. A VPN to a device outside (every AWS
  site-to-site VPN) needs that device. The firewalls of storage accounts and key
  vaults need the caller's network, and Docker Desktop shows every caller as
  127.0.0.1. An instance has no DNS name. Medium each, if a design needs one.
- 16. Azure: a file share knows a key and no person. Azure needs a domain for that,
  and there is no domain controller offline. Large.

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- AWS VPC peerings, Google network peerings and HA VPN, Azure VPN gateways, and public
  addresses between instances. Examples `aws-peering`, `gcp-vpn` and `azure-vpn`.
- Azure: access restrictions of web, function and container apps decide.
- Azure: Windows permissions on a file share, over SMB and REST.
- Azure: the files of an NFS share over REST, with hard links.
- All three: a virtual machine can be Ubuntu 22.04 or Debian 12. Bryan allowed both
  downloads on 2026-12-28 (292,535,296 and 348,520,960 bytes); they stay in
  `~/.nimbus/machines` and need no network again. Booted on EC2, Azure and Google.
  `NIMBUS_DOCKER_TESTS=1 NIMBUS_MACHINES=~/.nimbus/machines go test ./internal/engines/vm -run TestARealVirtualMachine -v`
  boots every system it finds, in about 70 s. CI gets Ubuntu 24.04 only.
- Found on the way and fixed: a Google startup script that Debian would not run from
  `/run`, two checks with one container name in one tick of the clock, firewall rules of a Google instance made with a short
  network link, a Google path judged as something it was not, and a VPN shared key
  that a Reader could have read.

## To check before a merge

- CI on the last commit. New in it: the three network steps, one in each instance job.
- `docs/MAP-LIVE-TEST.md`, before a release. Its rows for the peerings and VPNs were made on
  2026-12-29; the whole test is still to run.
