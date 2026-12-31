# Handoff: the four medium shortcomings

Branch `nimbus-mediums`, from `main` at `3abe61b`, on Windows. Bryan approved it and it was
merged into `main` on 2026-12-27.

## Where it stands

All four are done or decided, with the evidence in `docs/ROADMAP.md` (Shipped, 2026-12-26):

1. Role lists: read again by `tools/iamcheck`, nothing revised. The note stays, as it must.
2. The blob index's stale window: built.
3. Operations across a restart: Google's apply finishes. azurerm's does not while the port is
   closed, and does when something holds it. That process is what is left of number 10.
4. PostgreSQL: built, and proven on version 15 with azurerm, az and psql. Other versions were not
   run: each is an image to download.

## Tracker

It went on in `docs/HANDOFF-PROMPT-SMALLS.md`, with new numbers. What this job did:

| What | Provider | Size |
|---|---|---|
| Seven more EKS access policies, found by reading AWS's page again | AWS | S |
| `tools/iamcheck`, which reads the role pages again | all three | S |
| The blob index's stale window (`--blob-index-delay`), which was number 2 | Azure | M |
| Find by tags: a race, and answers on hierarchical accounts | Azure | S |
| An apply with Google's provider survives a restart | Google | M |
| A template deployment's operations survive a restart, and a failed one has them | Azure | S |
| PostgreSQL flexible servers run, which was finding 1 | Azure | L |
