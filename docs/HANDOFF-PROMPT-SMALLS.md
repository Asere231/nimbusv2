# Handoff: the small shortcomings

Branch `nimbus-smalls`, from `main` at `12a7109`, on Windows. Merged into `main` on 2026-12-27.

## Where it stands

Nine were looked at. Each was measured first, and closed only on proof. The evidence is in
`docs/ROADMAP.md` (Shipped, 2026-12-27).

- **Closed, seven:** 1, 2, 3, 12, 13, 19 and F1. Number 2 was never Nimbus's: `az` refuses the same
  command for a real Azure.
- **Still open, two:** 4 and 14. `tools/iamcheck` read all the pages again on 2026-12-27: 41 AWS
  policies, 25 EKS access policies, 54 Azure roles, 545 Google permissions and 712 action names, and
  nothing had changed. There is nothing to update, so they wait for the providers.
- **Found on the way and fixed:** no app could use its managed identity; a directory's SAS could list
  its neighbours; a line break in a SAS made a container's token into a queue's; an undelete was judged
  by the wrong path; an ES algorithm was taken for a key on any curve.

A weekly run of `tools/iamcheck` on GitHub would notice a revision without anybody running it. It is
not built, since it would send Bryan mail; it needs his word.

## Tracker

**20 shortcomings** (20 Known limits, no finding, nothing deferred). 27 when the job began.
Numbers are those of `docs/SHORTCOMINGS.md`, which were given again on 2026-12-27; the old one is in
brackets. Sizes: S is hours, M a day or two, L a project.

**Recommended next**

| # | What | Provider | Size | State |
|---|---|---|---|---|
| 7 (10) | A restart in the middle of an apply fails it | Azure (Google is fixed) | L | needs a process that holds the port, and only that: measured |

**Small, or waiting for somebody else**

| # | What | Provider | Size | Waits for |
|---|---|---|---|---|
| 1 (4) | Which roles exist is a transcription | all three | S | a revision; `tools/iamcheck` tells |
| 9 (14) | EKS access policies AWS does not print in full | AWS | S | AWS; `tools/iamcheck` tells |

**Large, for Bryan to choose**, in the order recommended. None is started.

| Order | # | What | Provider | Size | Why there |
|---|---|---|---|---|---|
| 1 | 7 (10) | A restart in the middle of an apply fails it | Azure | L | the only one whose fix is already measured |
| 2 | 4, 10 (7, 15) | EKS nodes are not instances, and their entry types | AWS | L | one job closes two; both engines exist |
| 3 | 18 (24) | One account per cloud | all three | L | opens cross-account roles, but touches every service |
| 4 | 3 (6) | Routers and NAT carry nothing | Google | L | needs Nimbus to carry traffic |
| 5 | 20 (26) | File shares cannot be mounted | Azure | L | needs an SMB or NFS server written by hand |
| 6 | 2 (5) | An instance is a container | all three | L | needs a hypervisor; best left as it is |

**Hard-closed: a rule of the project, or nothing to build**

| # | What | Provider | Size |
|---|---|---|---|
| 5 (8) | A presigned URL's signature | AWS | closed |
| 6 (9) | Runs recorded before snapshots | Nimbus | closed |
| 8, 13 (11, 18) | HSM keys, and an HSM's random numbers | Azure | closed |
| 11 (16) | A forged credential | all three | closed |
| 12 (17) | Vault-managed storage accounts, retired by Microsoft | Azure | closed |
| 14, 15 (20, 21) | Certificate mail, and outside issuers | Azure | closed |
| 16, 17 (22, 23) | Event Grid webhooks elsewhere, partner topics | Azure | closed |
| 19 (25) | A blob copy from another host | Azure | closed |

**Done in this job**

| Old # | What | Provider | Size |
|---|---|---|---|
| 1 | `x-ms-tags` holds 2 KiB | Azure | S |
| 2 | `az resource show` on a management group: az's own, two commands that work are documented | Azure | S |
| 3 | The `storage-blob-preview` extension works, through a new storage hostname | Azure | S |
| 12 | The curve P-256K | Azure | S |
| 13 | SAS forms of older versions | Azure | S |
| 19 | A secret renews itself, by event and function | Azure | M |
| F1 | The race check and az's SAS commands run on Windows | this PC | S |
