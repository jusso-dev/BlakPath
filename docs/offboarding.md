# Offboarding and erasure

BlakPath records human decisions. It does not score, rank, predict, infer,
auto-approve or auto-reject Aboriginality. Offboarding returns or removes
custody of records. It never creates an automated identity judgement.

This page states how long deleted data can remain in backups. Privacy notices
and council offboarding procedures need that period. It is not legal advice.
A council and its advisers choose the words they publish to applicants.

## What deletion means in the live system

- Organisation retention defaults live on
  `organisation_settings.retentionDefaults`. A soft delete (`deletedAt`) is
  reversible until a retention job hard-deletes the row.
- Retention jobs are tenant-scoped and audited
  (`docs/privacy-architecture.md`).
- A recorded determination or issued certificate is an official record. Backup
  expiry is not how an official record is kept or destroyed.
- The audit trail is not deleted row by row (`docs/audit-log-design.md`).
- Redis is not backed up. Queues and rate limits are ephemeral. Offboarding
  does not leave a Redis archive of personal information.

## How long deleted data remains in AWS Backup

Production recovery points are defined by
`infra/aws/backup-plan.example.yaml`. They stay in `ap-southeast-2` only. The
vault denies copies out, so there is no cross-region replica.

Vault `blakpath-production` is encrypted with a BlakPath CMK and locked in
**compliance mode**:

- **Minimum retention is 35 days.** No recovery point can be deleted sooner
  than 35 days after it was created. Compliance mode refuses an early delete,
  so an erasure request cannot be accelerated inside the vault.
- **Maximum retention is 90 days.** No recovery point is kept longer.
- **Continuous point-in-time recovery keeps 35 days** for RDS and for the
  evidence and quarantine buckets.
- **Daily snapshots keep 90 days.** One snapshot is taken at 03:00
  `Australia/Sydney` and deleted 90 days after that snapshot.
- **Cooling-off is 7 days.** After that, nobody, including the account root,
  can remove the lock or relax it.

Deleting a row, object or tenant from the live system does not delete the
copies inside existing recovery points.

Tenant key deletion: sealed database fields in RDS recovery points stay
ciphertext under the tenant CMK. S3 recovery points are re-encrypted under the
vault CMK, so deleting a tenant key does not shred that tenant's objects in
them before expiry. This is an open decision (`infra/aws/README.md`).

Worst case after a live delete: **90 days**. The daily snapshot that still
contains the data expires 90 days after that snapshot was taken. The 35-day
continuous window is shorter, so the daily snapshot sets the maximum. After
expiry, AWS Backup removes the recovery point. The vault is not a longer
archive.

The quarantine bucket is included. Uploads can contain personal information
before malware scanning finishes. A restored quarantine object is still
unscanned and must not be promoted or downloaded around the scanner.

## Tenant offboarding purge and destruction certificate

When an organisation completes offboarding, a platform operator executes the
live-system purge through `POST /api/admin/organisations/{id}/offboard`
(implemented by `ExecuteTenantOffboarding` in
`backend/internal/domains/governance/offboarding.go`). The endpoint requires
platform-operator authorisation, verified MFA, a `Destructive` step-up
authentication window, and a non-empty `reason` (5–500 characters).

The workflow fails closed before modifying any data:

1. **Closed-status precondition (`409 ORG_NOT_CLOSED`)** — The organisation's
   `organisations.status` must already be `closed`. Active, draft, onboarding,
   and suspended organisations are refused with zero S3 objects or database rows
   touched.
2. **Zero-legal-hold precondition (`409 OFFBOARDING_BLOCKED_LEGAL_HOLD`)** —
   Any active `legal_holds` row (`released_at IS NULL`) for the organisation
   blocks offboarding. Both the status and legal-hold checks are re-verified
   inside the final transaction under per-organisation advisory locks to prevent
   race conditions.
3. **Tenant-isolated S3 version purging** — Before any database rows are
   deleted, every object version and delete marker under the strictly validated
   `{organisation_id}/` prefix is removed from both the evidence bucket and the
   quarantine bucket (`S3PrefixPurger.PurgePrefixVersions`). Any S3 error aborts
   the offboarding immediately so database rows are never wiped ahead of object
   storage.
4. **Tenant-scoped database purge and statutory ledger preservation** — Inside a
   single RLS-scoped transaction (`db.ScopeFor(pool, orgID)`), operational
   tenant tables (applications, clients, meetings, decisions, certificates,
   evidence metadata, tasks, webhooks, API keys, SCIM/SSO credentials,
   correspondence, forms, teams, groups, memberships, retention policies,
   released legal holds, settings, and break-glass requests) are deleted in
   foreign-key-safe order:
   - Append-only statutory ledgers — **`audit_events`**,
     **`audit_integrity_checkpoints`**, and **`consent_records`** — are never
     deleted. Database triggers block `DELETE` on these ledgers while the
     organisation record exists, preserving tamper-evident audit and consent
     evidence. Where a `clients` row is referenced by a preserved
     `consent_records` row, its personal fields are scrubbed in place instead of
     cascading a delete into the consent ledger.
   - `organisations` remains in `closed` status and `organisation_keys` custody
     metadata is retained for key-destruction ceremonies.
5. **Non-PII destruction certificate and platform audit event** — Within the
   same transaction, BlakPath inserts a row into `destruction_certificates`
   containing strictly non-PII metadata (organisation ID, KMS key ARN and
   version or `"none"`/`0`, offboarding reason, purged table names and row
   counts, purged S3 object counts for evidence and quarantine buckets,
   preserved `audit_events` and `consent_records` counts, and completion
   timestamp) and appends a platform-chain `organisation.offboarded` event
   (`organisation_id = NULL`) to `audit_events`.

## What operators do on erasure or offboarding

1. Transition the organisation to `closed` (`POST /api/admin/organisations/{id}/status`),
   confirm all active legal holds are released, and run
   `POST /api/admin/organisations/{id}/offboard` to purge live buckets and
   operational tables and mint the `destruction_certificates` record.
2. Say, in the privacy notice, that backup copies can remain for up to 90 days
   and cannot be deleted sooner than the vault lock allows.
3. Do not restore a recovery point over the live environment to recover a
   single object after an erasure. A restore brings back later deletions too.
4. When an incident restore is required, restore into an isolated target.
   Before anyone is given access, re-apply every audited deletion that
   happened after the recovery point.
5. A litigation hold stops both retention jobs and tenant offboarding from
   purging live records. The hold does not extend backup retention past 90 days.
   Keep anything that must outlive 90 days in the live system under the hold.

## What this does not change

Application retention can be shorter or longer than 90 days. Shorter live
retention still leaves backup copies until the recovery point expires. Longer
live retention does not keep a backup past 90 days.
