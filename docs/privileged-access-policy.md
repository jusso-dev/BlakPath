# Privileged access governance policy

> **Foundational invariant:** BlakPath never determines Aboriginality. It does not
> score, rank, predict, infer, auto-approve, or auto-reject identity. Privileged
> access controls exist to protect community authority, tenant isolation, and the
> integrity of human decisions — never to let platform operators or scripts alter
> Confirmation of Aboriginality (CoA) records.

This policy governs privileged access across **platform operators (Yuma IT)** and
**tenant administrators (`organisation-admin` and delegated governance roles)** for
all BlakPath production infrastructure and application environments in
`ap-southeast-2` (Sydney, Australia).

## 1. Core principles

1. **Zero standing administrative access to production data.** No platform
   operator holds standing read or write access to production PostgreSQL data,
   evidence S3 buckets, Secrets Manager runtime secrets, EKS cluster-admin
   bindings, or any tenant organisation membership.
2. **Just-in-time (JIT), individually attributed access.** Every elevated
   infrastructure session is requested on demand through **AWS IAM Identity
   Center** with phishing-resistant MFA, bounded by a short session duration,
   linked to an approved ticket or incident reference, and attributed to a named
   individual in **AWS CloudTrail** and **EKS control-plane audit logs**.
3. **No ad-hoc SQL writes against production.** Production schema changes and
   operational state transitions execute solely through version-controlled
   migrations and audited, idempotent CLI Kubernetes Jobs.
4. **Least-privilege workload identities.** Application pods use dedicated **EKS
   Pod Identity** roles (`blakpath-web`, `blakpath-worker`) with no static IAM
   access keys; `blakpath-clamav` and `blakpath-migrate` hold no AWS role and
   mount no Kubernetes API token (`infra/aws/unused-access-review.md`).
5. **Cryptographic separation for customer-held keys.** Where a tenant uses a
   customer-held KMS CMK (`client_owned` or `client_owned_escrow`), revoking
   the key or grant immediately blocks platform and break-glass decryption within
   the five-minute data-key cache TTL ([`customer-held-keys.md`](customer-held-keys.md)).
6. **Mandatory separation of duties and independent review.** No person may
   self-approve break-glass elevation or sign off their own post-use or quarterly
   access review.

## 2. Scope and privileged roles

| Role tier                      | Examples                                                                 | Access boundary                                                                                                                                         | Standing production data access   |
| ------------------------------ | ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| **Platform operator**          | Yuma IT SRE, Security Owner, Cloud Engineer (`platform-operator` role)   | AWS account (`ap-southeast-2`), EKS cluster, RDS/S3/KMS infrastructure, platform onboarding/status actions                                              | **None** (JIT / break-glass only) |
| **Database migrator identity** | `blakpath_migrator` role via `/blakpath/production/migrator` secret      | Executed only by the release-pinned `blakpath-migrate-<git sha>` Job (`scripts/eks-deploy.sh`); never mounted into web or worker pods                   | **None** (schema DDL only)        |
| **Application runtime roles**  | `blakpath_app` DB role; `blakpath-web` / `blakpath-worker` Pod Identity  | Scoped SQL privileges (`audit_events` append-only; `UPDATE`/`DELETE` denied by `infra/postgres/audit-roles.sql`); scoped S3/KMS/SES policies            | Application-mediated only         |
| **Tenant administrator**       | Organisation `organisation-admin` and delegated `tenant:configure` roles | Strictly scoped to a single `organisation_id`; requires mandatory MFA (passkey or TOTP) and step-up re-authentication for sensitive security actions    | Own tenant only (role-scoped)     |
| **Escrow officers** (opt-in)   | Dual-control officers for `client_owned_escrow` tenants                  | Isolated escrow vault account only; requires dual control plus signed tenant signatory authorisation ([`key-escrow-runbook.md`](key-escrow-runbook.md)) | **None** in normal operation      |

## 3. Zero standing access and JIT elevation (AWS, EKS, RDS)

### 3.1 AWS IAM Identity Center (JIT elevation)

- All human access to the BlakPath AWS account (`ap-southeast-2`) must
  authenticate through **AWS IAM Identity Center** using phishing-resistant MFA
  (FIDO2 hardware security key or WebAuthn passkey).
- **Standing IAM users and long-lived access keys are prohibited** for human
  operators and production workloads (including retiring legacy SMTP IAM users
  such as `blakpath-ses-smtp`, per [`production-readiness.md`](production-readiness.md)).
- Standard day-to-day operator access is limited to a **non-data observability
  permission set** (CloudWatch logs/metrics, GuardDuty/Security Hub dashboards,
  backup job status, EKS pod health — no S3 evidence read, no KMS decrypt on
  tenant/evidence CMKs, no Secrets Manager value reads).
- Elevated AWS or EKS permission sets require a **JIT elevation request**:
  1. Open a tracked change ticket or security incident ticket stating the exact
     target resource, reason, and time window.
  2. Obtain approval from a second authorised operator (Platform Incident Lead,
     Security Owner, or designated peer reviewer).
  3. Assume the time-boxed IAM Identity Center permission set (maximum session
     duration **1 hour** for administrative/EKS changes; **4 hours** maximum for
     active SEV1/SEV2 incident containment).
  4. Session expires automatically; no standing group assignment persists after
     the ticket closes.

### 3.2 Attribution via CloudTrail and EKS control-plane logs

- **AWS CloudTrail** (`infra/aws/account-guardrails.example.yaml`) records all
  management events, KMS cryptographic operations, Secrets Manager reads, and S3
  object-level data events into an encrypted, immutable log store in
  `ap-southeast-2` (`alias/blakpath-security-logs`). Every API call records the
  named IAM Identity Center principal and session metadata.
- **EKS control-plane audit logging** (`infra/aws/eks-cluster-guardrails.json`)
  captures all five log streams (`api`, `audit`, `authenticator`,
  `controllerManager`, `scheduler`) against the private EKS API endpoint
  (`docs/adr/0001-dedicated-cluster.md`).
- **RDS access controls:** Production PostgreSQL sits in private subnets behind
  RDS Proxy with `rds.force_ssl=1` and `sslmode=verify-full`. Direct public
  connectivity, SSH bastions with shared keys, and standing `psql` superuser
  sessions are forbidden.
- **External Secrets boundary:** `/blakpath/production/*` Secrets Manager keys
  sync only into the `blakpath` namespace via `infra/aws/eks-boundary.example.yaml`.
  Runtime pods never hold `secretsmanager:GetSecretValue`.

## 4. Ban on ad-hoc SQL writes against production

Direct ad-hoc SQL write statements (`INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`,
`ALTER`, `DROP`, or `COPY` writes) against the production PostgreSQL database
are **strictly prohibited**.

### 4.1 Permitted production operational paths

| Operation                                                            | Mandatory mechanism                                                                                                            | Audit & safety controls                                                                                                                                                                      |
| -------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Schema migrations**                                                | Release-pinned Kubernetes Job `blakpath-migrate-<git sha>` (`infra/k8s/base/jobs/migrate.yaml`) run by `scripts/eks-deploy.sh` | Runs only after `release-check` passes; uses `blakpath_migrator` secret isolated from runtime pods; peer-reviewed SQL migrations in `src/db/migrations/`                                     |
| **Permission catalogue & system role seed**                          | `node /app/seed.cjs` via `infra/k8s/base/jobs/seed.yaml` (`pnpm db:seed`)                                                      | Seeds permission catalogue and system role templates only; `NODE_ENV=production` refuses developer accounts; no AWS IAM role mounted                                                         |
| **Initial empty-database admin invite**                              | `node /app/invite-first-admin.cjs` via `infra/k8s/base/jobs/invite-admin.yaml` (`pnpm admin:invite`)                           | Bootstraps the first organisation on an empty database only; refuses once any organisation exists; emails invite via SES without printing secrets                                            |
| **Tenant provisioning, readiness, agreement recording & activation** | `node /app/provision-organisation.cjs` via `infra/k8s/base/jobs/provision-organisation.yaml` (`pnpm org:provision`)            | Runs under `blakpath_app` (`DATABASE_URL`); requires `--operator-email` and `--confirm-production <slug>`; idempotent on slug; writes to platform audit chain; grants zero tenant membership |
| **Tenant lifecycle status changes (suspend / close / reactivate)**   | Authenticated API `POST /api/admin/organisations/{id}/status` (recent step-up sign-in)                                         | Appended to platform audit chain; activation enforces validated tenant KMS key                                                                                                               |
| **Key replacement / rewrap & encryption backfill**                   | Audited CLI Jobs (`scripts/encryption-backfill.ts`, `scripts/tenant-cmk.ts`) following [`key-lifecycle.md`](key-lifecycle.md)  | Scoped temporary key access (`infra/aws/key-replacement-access.example.yaml`) revoked immediately on completion                                                                              |

### 4.2 Absolute prohibitions

Operators must **never**:

- Insert, edit, delete, or "repair" any row in `audit_events` or bypass the
  hash-chain verification job (`docs/operations-runbook.md`).
- Manually change an evidence record's scan state from `quarantined` or
  `infected` to `clean`, or promote/download an unscanned object.
- Insert an organisation row, membership, determination, or certificate directly
  via SQL.
- Disable RDS SSL enforcement, AWS Backup vault compliance locks
  (`blakpath-production`, 35–90 days), S3 Object Lock on
  `S3_BUCKET_AUDIT_ANCHORS`, or EKS Pod Security `restricted` enforcement.
- Copy production database dumps or evidence objects to developer laptops or
  non-`ap-southeast-2` environments.

## 5. Break-glass access and mandatory post-use review

Break-glass access exists solely for **SEV1/SEV2 security incidents**, **critical
availability restoration**, or **tenant-authorised forensic investigation** where
standard observability and audited CLI Jobs are insufficient.

### 5.1 Break-glass guardrails

1. **Read-only by default.** Break-glass infrastructure roles and application
   break-glass sessions are **read-only**. Any state-changing remediation must
   still follow a peer-reviewed hotfix deployment or an audited CLI Job.
2. **Time-boxed.** Break-glass elevation is limited to **2 hours** by default
   (hard maximum **4 hours**), after which IAM Identity Center credentials and
   application break-glass grants automatically expire.
3. **Approval & tenant notification.**
   - Infrastructure break-glass requires approval from the **Platform Incident
     Lead** or **Security Owner** (two-person rule).
   - Tenant-scoped application break-glass requires prior written or recorded
     authorisation from the affected organisation's **Organisation Administrator
     or Tenant Privacy Officer** (except where an active SEV1 containment threat
     prevents prior contact, in which case the tenant must be notified within
     4 hours under [`incident-response.md`](incident-response.md)).
4. **Telemetry & alerting.** Every break-glass activation triggers an immediate
   alert to the on-call channel and the Security Owner, writes an immutable
   event to the platform/tenant audit chain (`break_glass.*`), and is recorded
   in CloudTrail.
5. **No data exfiltration.** Never paste applicant names, genealogy, evidence
   contents, bearer links, or secrets into tickets, chat, or screenshots.
6. **Customer-held key supremacy.** Break-glass cannot bypass a disabled or
   revoked customer-held KMS CMK.

### 5.2 Mandatory post-use review (within 5 business days)

Every break-glass activation — whether infrastructure or application-level —
must undergo a documented **post-use review** within **5 business days** of the
session ending, conducted by an **independent reviewer** (the Security Owner or
a peer who did not request or use the break-glass session):

- [ ] **Trigger verified:** Incident or change ticket ID matches a valid
      SEV1/SEV2 incident or tenant-authorised investigation.
- [ ] **Approval recorded:** Two-person approval (and tenant custodian approval
      where tenant data was in scope) is attached to the ticket.
- [ ] **Duration & revocation confirmed:** Session stayed within the approved
      time box and all temporary credentials/grants expired or were revoked.
- [ ] **Activity audited:** CloudTrail events, EKS audit logs, and BlakPath
      audit-chain rows for the exact window were inspected; zero unauthorised
      writes, exports, or cross-tenant accesses occurred.
- [ ] **Tenant review handoff:** For tenant-scoped break-glass, the affected
      organisation's `audit:view` reviewer was notified so the activation is
      reviewed on `/audit/review` ([`audit-monthly-review.md`](audit-monthly-review.md)).
- [ ] **Root cause & follow-up:** Any operational gap that forced break-glass is
      logged as an engineering issue so routine workflows do not require
      break-glass in future.
- [ ] **Independent sign-off:** Reviewer name, date, outcome, and ticket
      reference recorded in the privileged-access register (containing zero
      applicant PII or secrets).

## 6. Tenant administrator governance

Tenant organisations govern their own administrative roles within their isolated
tenant boundary (`docs/authorization-matrix.md`, `docs/council-trust-model.md`):

- **Mandatory MFA & step-up:** Every staff member — including every
  `organisation-admin` — must enrol a WebAuthn passkey or verified TOTP
  authenticator before organisation tools unlock. Sensitive security settings
  (encryption keys, SSO providers, SCIM credentials, API keys, webhooks, tenant
  activation) require recent step-up re-authentication.
- **Minimum two administrators (recommended):** Organisations should maintain at
  least two named `organisation-admin` accounts so leave or offboarding does not
  create lockouts or force platform intervention.
- **Entra ID SSO & SCIM controls:** Verified DNS domains
  (`_blakpath-verify.<domain>`) and Entra `amr` MFA claims are enforced on SSO
  sign-in. SCIM credentials (`POST /api/scim/credentials`) disallow provisioning
  `organisation-admin` unless explicitly created with
  `allowOrganisationAdmin: true` (`docs/council-onboarding.md`).
- **Separation of duties:** Application RBAC enforces separation of duties
  across sensitive workflow actions (`docs/authorization-matrix.md`); tenant
  administrators must not share accounts or credentials.
- **Prompt offboarding:** When a council or community staff member leaves or
  changes role, the tenant administrator must immediately revoke their
  membership (or disable them in Entra ID / SCIM), which invalidates active
  sessions.

## 7. Quarterly access-review SOP

The **Security Owner** (with platform engineering and tenant liaison support)
executes a formal **Quarterly Access Review** at the start of each calendar
quarter (**Q1: January, Q2: April, Q3: July, Q4: October**), completing all
remediations and sign-off within **15 business days**.

> Tenant monthly audit reviews (`docs/audit-monthly-review.md`, recorded at
> `/audit/review`) cover day-to-day tenant activity. This quarterly SOP covers
> platform privileged access, tenant administrative posture, machine credentials,
> and verification that monthly audit reviews are occurring.

### 7.1 Step-by-step review procedure

1. **Platform operators & infrastructure principals**
   - Export active **AWS IAM Identity Center** users, group memberships, and
     permission-set assignments for the `ap-southeast-2` production and staging
     accounts; verify zero standing administrative bindings and confirm every
     operator has active phishing-resistant MFA and current privacy/cultural-safety
     training ([`privacy-roles-and-training.md`](privacy-roles-and-training.md)).
   - Review **EKS access entries and RBAC** (`ClusterRoleBinding` / `RoleBinding`)
     in namespace `blakpath` and cluster scope; confirm no unexpected human or
     service-account bindings exist.
   - Review **AWS IAM Access Analyzer unused-access findings** against
     [`infra/aws/unused-access-review.md`](../infra/aws/unused-access-review.md);
     remove any unused permissions rather than broadening policies.
   - Review **GitHub repository governance**: `.github/CODEOWNERS`, `main` branch
     protection ruleset (`docs/branch-protection.md`), and `production`
     deployment environment approvers.
   - Review active **`platform-operator`** accounts in BlakPath; disable any
     departed or inactive (> 90 days) operator immediately.
   - Review **KMS key policies** (platform CMK, evidence CMK, CoA signing CMK,
     audit-anchor signing CMK) and **Secrets Manager** resource policies
     (`infra/aws/eks-boundary.example.yaml`).

2. **Tenant administrators**
   - Coordinate with each active organisation's primary contact to confirm their
     active `organisation-admin` roster is current, every administrator has
     verified MFA, and no dormant (> 90 days) or departed staff accounts remain
     active.
   - Verify each tenant's verified SSO domains and Entra ID bindings (if enabled)
     remain authorised and enforce MFA `amr` claims.

3. **API keys**
   - Have each tenant review active API keys on `/settings/api-keys` (platform
     checks aggregate metadata/health only; never inspects tenant secrets):
     confirm active owner, least-privilege scope, last-used timestamp, and revoke
     any key unused for > 90 days or lacking a documented integration owner.

4. **SCIM credentials**
   - Review all active per-organisation SCIM credentials
     (`/api/scim/credentials`): verify each credential has an active IdP owner,
     confirm rotation schedule (at least annually or on administrator turnover),
     and explicitly re-approve or revoke any credential with
     `allowOrganisationAdmin: true`.

5. **Webhook endpoints & external integrations**
   - Review registered tenant webhook endpoints: verify HTTPS-only URLs pass
     SSRF allowlist rules, confirm every stored signing secret is envelope
     ciphertext (rotate any non-compliant secret immediately, per
     [`production-readiness.md`](production-readiness.md)), and disable stale or
     persistently failing endpoints.
   - Where bilateral Microsoft Outlook Calendar sync is enabled
     (`docs/outlook-calendar-sync.md`), confirm app registration secrets are
     within rotation window and no revoked staff connections remain active.

6. **Audit-log review cadence & chain integrity**
   - Verify every active tenant has recorded its monthly audit reviews
     (`audit.monthly_review_recorded` via `/audit/review`) for all three months of
     the preceding quarter ([`audit-monthly-review.md`](audit-monthly-review.md));
     follow up with any tenant with missing periods.
   - Verify daily external audit-anchor verification (`S3_BUCKET_AUDIT_ANCHORS`)
     and platform/tenant hash-chain checks reported zero unresolved
     `audit_integrity_failure` events.
   - Reconcile **100%** of break-glass activations in CloudTrail and BlakPath
     audit logs against completed 5-business-day post-use review records.

7. **Remediation & sign-off**
   - Revoke any unauthorised, dormant, or excess access within **24 hours** (same
     day for privileged accounts).
   - File the completed evidence checklist in the restricted governance archive
     with **independent sign-off** by the Security Owner and Platform Privacy
     Officer (or deputy where the Security Owner is under review).

### 7.2 Quarterly access-review evidence checklist

Copy this checklist for each quarter and retain the completed record (with **no**
personal applicant data, evidence, or secret values) for at least **7 years** to
support council audits and ISO 27001 / SOC 2 evidence collection.

```markdown
# Quarterly Access Review Record — YYYY-Q#

- **Review period:** YYYY-MM-DD to YYYY-MM-DD
- **Review lead:** <Name / Role>
- **Independent approver:** <Name / Role (must differ from review lead)>
- **Completion date:** YYYY-MM-DD

## Evidence checklist

- [ ] **IAM Identity Center:** User/group/permission-set export reviewed; zero standing prod admin access; phishing-resistant MFA verified for 100% of operators.
- [ ] **EKS & AWS IAM:** EKS access entries, namespace `blakpath` RBAC, Pod Identity associations, and IAM Access Analyzer unused-access findings reviewed against `infra/aws/unused-access-review.md`.
- [ ] **GitHub & CI/CD:** `CODEOWNERS`, `main` ruleset, and `production` deploy approvers verified.
- [ ] **Platform operators:** Active `platform-operator` accounts reconciled; training status confirmed current per `docs/privacy-roles-and-training.md`.
- [ ] **Tenant administrators:** Attestation obtained from each active organisation confirming current `organisation-admin` roster, MFA, and SSO domain bindings.
- [ ] **API keys:** Active per-organisation API keys reviewed; unused (> 90 days) or unowned keys revoked.
- [ ] **SCIM credentials:** Active SCIM credentials reviewed; `allowOrganisationAdmin: true` flags explicitly re-approved or removed; rotation dates verified.
- [ ] **Webhook endpoints:** Active webhook URLs, envelope-encrypted secrets, and delivery health reviewed; stale endpoints removed.
- [ ] **Audit-log cadence:** Monthly `audit.monthly_review_recorded` coverage verified for all 3 months; `S3_BUCKET_AUDIT_ANCHORS` integrity checks clean.
- [ ] **Break-glass reconciliation:** 100% of CloudTrail & BlakPath break-glass activations matched to signed post-use review tickets (count: ___).
- [ ] **Ad-hoc SQL check:** Zero direct production SQL write sessions in RDS/CloudTrail logs; all changes linked to release migrate or audited CLI Jobs.

## Findings & revocations (opaque IDs and ticket numbers only — no PII/secrets)

| Finding ID | Domain | Summary | Ticket / Action | Completed date |
| ---------- | ------ | ------- | --------------- | -------------- |
|            |        |         |                 |                |

## Sign-off

- **Review lead:** ___________________________ Date: YYYY-MM-DD
- **Independent approver:** __________________ Date: YYYY-MM-DD
```

## Related documents

- [`audit-monthly-review.md`](audit-monthly-review.md) — monthly tenant audit-log checklist (`/audit/review`)
- [`authorization-matrix.md`](authorization-matrix.md) — tenant roles, permission keys, and separation of duties
- [`council-onboarding.md`](council-onboarding.md) — audited tenant provisioning (`provision-organisation.cjs`, `invite-first-admin.cjs`)
- [`customer-held-keys.md`](customer-held-keys.md) — customer-held KMS CMKs and break-glass boundaries
- [`incident-response.md`](incident-response.md) — SEV1–SEV4 incident escalation and NDB response
- [`privacy-roles-and-training.md`](privacy-roles-and-training.md) — training prerequisites before operational role assignment
- [`infra/aws/unused-access-review.md`](../infra/aws/unused-access-review.md) — static and Access Analyzer review of EKS workload roles
