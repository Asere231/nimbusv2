# Handoff: the doable ones (2026-12-29)

Branch `nimbus-doable`, from main 286781f. Merged into main on 2026-12-30 (bf1e39e), as Bryan approved.

## Shortcomings tracker

**Total: 15 Known limits** (16 when the job began): number 16 is closed, and 2 and 3 are
smaller. Numbers are those of `docs/SHORTCOMINGS.md`.

**Recommended next**: none. What is left needs a decision, a revision by somebody else or a
design that asks for it.

**Small, or waiting for somebody else**

- 1. All three: the role catalogues are curated. Read again on 2026-12-29 with
  `tools/iamcheck`: 41 AWS policies, 54 Azure roles, 592 Google permissions, 0 differences.
- 2. All three: a virtual machine is one of eleven systems on x86-64. Another is small to
  medium, and a download. On a Mac with Apple silicon it is Ubuntu 24.04 for arm64, emulated.
- 3. All three: names are in hosts files and `dig` finds none (a name server and private DNS
  zones: medium), nothing but the way out is asked about pods (large), transit gateways are
  not served (medium).
- 7. AWS: twelve EKS access policies that AWS does not print in full. Read again on 2026-12-29:
  still not. Small, when it does.

**Hard-closed**: the other eleven (4, 5, 6 and 8 to 15), each with its reason in SHORTCOMINGS.

**Done in this job**

- All three: virtual machines of Rocky Linux 10 and 9, AlmaLinux 9, Amazon Linux 2023, openSUSE
  Leap 15.6 and Debian 11.
- AWS: site-to-site VPNs with strongSwan, and a simulated device to prove them. `aws-vpn`.
- Azure: the firewalls of storage accounts and key vaults decide by who calls. `azure-firewall`.
- Azure: the users and groups of an Active Directory domain on a file share. `azure-files-ad`.
- Azure: a web app's rule may name a subnet.
- Found on the way and fixed: a regenerated storage key that a restart forgot; `regenerateKey`
  that changed `key1` for any name it did not know; EC2 ids taken for another kind's; doors that
  other computers could have used.
- Found by the code and security reviews at the end, thirteen, all fixed, most with a test: the ones
  that matter most are in `docs/CHANGELOG.md`.
- Three more after those, fixed with tests: an approved private endpoint could be moved to another
  subnet; another computer could count as this one on Docker Engine; and a connection from before a
  firewall stayed open as nobody's (shown with a real container, then fixed).

## Downloads

Checksums compared with the published ones. The systems stay in `~/.nimbus/machines` and need no
network again.

| what | bytes |
|---|---|
| Debian 11 | 288,358,400 |
| Rocky Linux 10 | 568,000,512 |
| Rocky Linux 9 | 649,199,616 |
| AlmaLinux 9 | 584,974,336 |
| Amazon Linux 2023 | 1,673,723,904 |
| openSUSE Leap 15.6 | 276,980,736 |
| strongSwan and BIRD, with Alpine (`nimbus vpn get`) | 13,149,120 |
| Samba's domain controller and client, with Kerberos (the example's own) | 51,010,540 |

## Before a release: a Mac first

Bryan decided on 2026-12-30: no release and no new version until a Mac has been tried. It was,
and he asked for 0.30.0 the same day. What was run there, on main:

1. **Done on 2026-12-30**: `git pull`, `go build -o bin/nimbus ./cmd/nimbus`, `go test ./...`, and `node --test 'test/ui/*.test.js'`.
2. **Done on 2026-12-30**, with API calls and `aws`, not with the examples: a real virtual machine on
   each cloud, Ubuntu 24.04 for arm64, emulated, on an M2. SSH, the startup script and a data disk.
3. **Done on 2026-12-30**: the whole map, 220 of 220 types in 3D and in 2D
   ([MAP-LIVE-TEST.md](MAP-LIVE-TEST.md)). The 2D page's memory was not watched.
4. **Not done**, by hand: a trackpad, a phone and the night, which no program judges.

## To check before a merge

- CI on the last commit. New in it: the steps for `aws-vpn`, `azure-firewall` and `azure-files-ad`, and
  two tests with a real Docker. The race check runs there alone.
- The first run (52610401479) was red for three reasons, none of them in the server: the door tests
  changed plain variables that the server's goroutines read; one of them took the bridge's address, which
  Docker Engine's containers call the host by, for another address of the computer; and `verify.sh` of
  `azure-files-ad` was committed on Windows without its executable bit.
- The second (52667887439) had one failure left, and a real one: the race check met the listener in
  front of the doors writing why it ended while somebody read it. Fixed, with a test.
