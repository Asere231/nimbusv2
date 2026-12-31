# Handoff: Debian 13 and Ubuntu 26.04 (2026-12-29)

Branch `nimbus-debian13-ubuntu2604`, from main a44b0f6. Not merged: Bryan approves that.

## Shortcomings tracker

**Total: 16 Known limits**, as when the job began: number 2 is smaller, and none is gone.
Numbers are those of `docs/SHORTCOMINGS.md`.

**Recommended next**

- 2. All three: another system for a virtual machine. Medium each, as these have other
  package and network tools or are older, and each a download that Bryan has to allow.
  The sizes were asked of the servers on 2026-12-29:

  | system | bytes |
  |---|---|
  | openSUSE Leap 15.6 | 276,980,736 |
  | Debian 11 | 288,358,400 |
  | Rocky Linux 10 | 568,000,512 |
  | AlmaLinux 9 | 584,974,336 |
  | Rocky Linux 9 | 649,199,616 |
  | Amazon Linux 2023 | 1,673,723,904 |

**Small, or waiting for somebody else**: 1, 3, 7 and 16, as in
[HANDOFF-PROMPT-ACTIONABLE.md](HANDOFF-PROMPT-ACTIONABLE.md).

**Hard-closed**: the other eleven, each with its reason in SHORTCOMINGS.

**Done in this job**

- All three: Debian 13 and Ubuntu 26.04, each booted with Terraform on AWS, Azure and
  Google with a data disk, a clean plan and a clean destroy, and with no internet:
  15 and 18 seconds.
- Found on the way and fixed: Debian 13 started again for ever without a graphics card;
  Azure ran Debian 12 for a Debian 13 image; and the real machine test told a machine the
  names of its disks beside Nimbus, so that the older list could be the last.

## To check before a merge

- CI on the last commit. It boots Ubuntu 24.04 alone: the other four were booted on the Windows
  PC, each with both kinds of disk.
- `docs/MAP-LIVE-TEST.md`, before a release.
