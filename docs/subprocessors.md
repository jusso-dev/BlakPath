# Sub-processor register

> **Foundational invariant:** BlakPath never determines Aboriginality. No
> sub-processor evaluates, scores, ranks, predicts, infers, approves, or rejects
> identity. Every determination is made exclusively by authorised humans within the
> participating Aboriginal and Torres Strait Islander organisation.

This register lists the third-party infrastructure sub-processors used by **Yuma IT**
to operate BlakPath in production, the categories of data they handle, their hosting
region, key security and compliance controls, and our advance change-notice
commitments.

**Last reviewed:** December 2026

## Australian data sovereignty and no overseas transfer

- **No overseas transfer of CoA or genealogy data:** All Confirmation of
  Aboriginality (CoA) applications, genealogy and family-link records, supporting
  evidence files, committee deliberations and decisions, certificates,
  correspondence, consent records, audit logs, and encrypted backups are stored and
  processed exclusively in **Australia (`ap-southeast-2`, Sydney)**.
- **Backup vault regional lock:** Production recovery points in AWS Backup
  (`blakpath-production`) are locked in compliance mode (35–90 days) inside
  `ap-southeast-2` and deny cross-region copies (`docs/offboarding.md`).
- **No offshore AI or third-party scanning:** Uploaded evidence is never sent to
  offshore malware scanners or third-party AI APIs. Malware scanning runs on
  self-hosted ClamAV pods inside our own `ap-southeast-2` cluster (see
  [Self-hosted components](#self-hosted-components-not-third-party-sub-processors)).
- **APP 8 alignment:** BlakPath is architected so participating organisations do not
  disclose CoA, genealogy, or evidence records to overseas recipients. Where an
  organisation chooses to deploy optional Cloudflare edge protection in front of the
  Australian origin (see table below), Cloudflare acts solely as an encrypted transit
  and WAF/DDoS edge with no persistent storage of CoA records; organisations
  requiring strict in-country TLS termination may enable Cloudflare Regional Services
  (Australia) or terminate directly on AWS WAFv2 / ALB in `ap-southeast-2`.

## Public sub-processor register

| Provider                                          | Service / Component                                                         | Purpose                                                                                                                                                                                                              | Data Categories                                                                                                                                                                                                                                      | Hosting Region                                                                                                                                                                                                     | Security & Compliance Notes                                                                                                                                                                                                                                                              | Change Notice Period |
| ------------------------------------------------- | --------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------- |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon RDS (PostgreSQL)**                                                 | Primary relational database hosting tenancy, CoA applications, genealogy/family links, decisions, certificates, consent ledger, rights requests, correspondence metadata, auth/RBAC, and tamper-evident audit chains | Encrypted sensitive fields (applicant names, intake, genealogy, notes, rationale, correspondence bodies, consent snapshots/witness/guardian details); structured lifecycle metadata; user auth metadata; audit events (IP/user-agent, coded actions) | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | Storage encryption with CMK plus application-level AES-256-GCM envelope encryption under per-organisation CMKs (`organisation_keys`); `rds.force_ssl=1` / `sslmode=verify-full`; private subnets; IRAP assessed (PROTECTED), ISO 27001, SOC 2 Type II                                    | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon ElastiCache (Redis)**                                              | Ephemeral background job queues (BullMQ), distributed rate-limiting counters, and short-lived operational coordination                                                                                               | Opaque identifiers only (`organisationId`, `correlationId`, job/record UUIDs, backfill cursors) and rate-limit buckets — **no** applicant names, genealogy, evidence bytes, or email bodies                                                          | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | TLS in transit, Redis AUTH, private subnets, `noeviction`; not backed up (ephemeral only); IRAP assessed (PROTECTED), ISO 27001, SOC 2 Type II                                                                                                                                           | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon S3**                                                               | Object storage for uploaded evidence documents, malware quarantine bucket, generated certificate/letter PDFs, temporary CSV exports (7-day expiry), and external audit-anchor bucket                                 | Encrypted evidence uploads, quarantined pre-scan uploads (2-day expiry), certificate/correspondence PDFs, temporary report CSVs, and signed daily audit chain-head anchors (hashes/counts only)                                                      | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | Public access blocked, TLS enforced, versioning enabled; tenant objects use per-organisation CMK (`SSE-KMS`, Bucket Keys off); audit anchors protected with S3 Object Lock (compliance mode); IRAP assessed (PROTECTED), ISO 27001, SOC 2 Type II                                        | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **AWS KMS**                                                                 | Key management for per-organisation CMKs (field envelope encryption & S3 SSE-KMS), platform CMK, certificate signing key, and audit-anchor signing key                                                               | Cryptographic key material and KMS encryption-context metadata (`{org_id, purpose}`) — KMS never persists application records                                                                                                                        | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | FIPS 140-3 Level 3 validated HSMs; strict IAM/key-policy encryption-context enforcement; supports customer-held CMKs / XKS so tenants can fail closed on revocation; all calls logged to CloudTrail; IRAP assessed (PROTECTED)                                                           | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon EKS**                                                              | Managed Kubernetes control plane and private worker nodes running the BlakPath web application, background worker, and self-hosted ClamAV scanner pods                                                               | In-memory request/job processing only during authorised operations (no persistent CoA storage on nodes)                                                                                                                                              | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | Private Kubernetes API endpoint, KMS envelope encryption for Kubernetes secrets (`alias/blakpath-eks-secrets`), EKS Pod Identity (no static IAM access keys), all 5 control-plane log types enabled; IRAP assessed (PROTECTED)                                                           | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon SES**                                                              | Transactional outbound email delivery (staff and form invitations, explicit human-sent case correspondence letters, calendar reminders, authentication emails)                                                       | Recipient email addresses, email subjects, and transactional/letter email bodies in transit to recipient mail servers; bounce/complaint suppression stores SHA-256 address hashes only                                                               | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | IAM-authenticated SES API under workload role (no SMTP user or static access keys); TLS delivery; correspondence bodies are decrypted in worker memory from `correspondence_messages` only at send time; IRAP assessed (PROTECTED)                                                       | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **Amazon CloudWatch, AWS CloudTrail, AWS Backup, GuardDuty & Security Hub** | Structured JSON operational logs, alerting metrics, security/audit trail of AWS API & S3 data events, compliance-locked encrypted backups, and account threat detection                                              | Operational telemetry with PII redaction; AWS API/KMS/S3 metadata (CloudTrail); encrypted RDS & S3 recovery points (35-day PITR / 90-day daily snapshots)                                                                                            | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | CloudTrail encrypted with `alias/blakpath-security-logs` (multi-region visibility, stored exclusively in `ap-southeast-2`); AWS Backup vault (`blakpath-production`) compliance-locked (35–90 days) with cross-region copy denied; Security Hub FSBP v1.0.0 & CIS v5.0.0                 | 30 calendar days     |
| **Amazon Web Services Australia Pty Ltd (AWS)**   | **AWS Secrets Manager**                                                     | Storage and scoped sync of platform runtime and database migration secrets                                                                                                                                           | Platform infrastructure secrets only (database credentials, auth signing secret) — **never** applicant, CoA, or genealogy data                                                                                                                       | `ap-southeast-2` (Sydney, Australia)                                                                                                                                                                               | KMS-encrypted; isolated secret-sync IAM boundary (`infra/aws/eks-boundary.example.yaml`); web and worker pods have no direct Secrets Manager access; IRAP assessed (PROTECTED)                                                                                                           | 30 calendar days     |
| **Cloudflare, Inc.** _(optional production edge)_ | **Cloudflare DNS, WAF & DDoS Protection**                                   | Outer-layer DNS resolution, DDoS mitigation, TLS edge termination, and IP-based rate limiting (`infra/cloudflare/waf-rate-limits.example.yaml`) in front of the `ap-southeast-2` origin ALB                          | Network/HTTP transit metadata (source IP, request path, rate-limit counters) and encrypted HTTPS traffic in transit only; **no persistent storage** of CoA or genealogy records                                                                      | Australian edge PoPs (Sydney, Melbourne, Brisbane, Perth, Adelaide) for Australian traffic; global Anycast network for DNS/routing metadata (or direct AWS WAFv2 in `ap-southeast-2` if Cloudflare is not enabled) | Authenticated Origin Pulls (mTLS) restrict origin ALB ingress to Cloudflare CIDRs; `Cache-Control: no-store` on sensitive/authenticated API responses; SOC 2 Type II, ISO 27001, IRAP assessed; Cloudflare Regional Services (Australia) available for strict in-country TLS termination | 30 calendar days     |

## Self-hosted components (not third-party sub-processors)

The following security components run **inside BlakPath's own `ap-southeast-2` EKS
cluster** and do not transfer personal information or evidence to any third party:

- **ClamAV malware scanner (`clamd`):** Scans every uploaded evidence file from the
  quarantine bucket before promotion. The worker decrypts file bytes in memory,
  streams them to the in-cluster ClamAV pod over private VPC networking, and zeroes
  the buffer before returning. Decrypted files are never written to disk and never
  leave AWS `ap-southeast-2`. ClamAV pods have no IAM role and no internet egress.
- **Private ClamAV signature mirror (`blakpath-clamav-mirror`):** Periodically pulls
  public ClamAV malware signature databases (which contain zero customer data) into
  the cluster so scanner pods never make outbound internet connections.

## Customer-controlled integrations (not BlakPath sub-processors)

Participating organisations may optionally configure integrations with services they
own and control. Because those endpoints are chosen, authorised, and governed
directly by the organisation, they are **customer-controlled services**, not BlakPath
sub-processors:

- **Customer-held KMS keys (BYOK / HYOK / XKS):** Tenant-owned AWS KMS CMKs or
  External Key Store keys in the organisation's own AWS account
  (`docs/customer-held-keys.md`).
- **Organisation SSO & SCIM (e.g. Microsoft Entra ID):** Staff authentication and
  directory provisioning configured by the organisation administrator.
- **Organisation webhooks:** Outbound event notifications delivered to HTTPS
  endpoints configured and verified by the organisation.
- **Opt-in MCP read-only integrations:** Disabled by default (`AI_FEATURES_ENABLED`
  and `aiFeatures` off); requires explicit organisation governance approval,
  step-up authentication, and a declared destination before any read-only tool
  endpoint is opened (`docs/privacy-architecture.md`).

## Change notification and objection process

1. **Advance notice:** Yuma IT provides at least **30 calendar days' advance written
   notice** to registered Organisation Administrators before:
   - onboarding a new sub-processor that processes tenant or personal information;
   - replacing an existing sub-processor; or
   - changing the hosting region of any sub-processor handling tenant data.
2. **Emergency security substitutions:** If an urgent security or availability event
   requires an immediate mitigation change, Yuma IT will notify Organisation
   Administrators as soon as practicable and will never move CoA, genealogy, or
   evidence data outside Australia.
3. **Right to object and offboarding:** An organisation that objects on reasonable
   data-protection, sovereignty, or cultural-safety grounds within the 30-day notice
   window may request remediation or exercise its contractual offboarding and
   customer-held key revocation rights before the change takes effect
   (`docs/offboarding.md`, `docs/key-lifecycle.md`).
4. **Annual review:** This register is reviewed at least annually and updated
   whenever production architecture changes.

## Related documents

- [`privacy-architecture.md`](privacy-architecture.md) — encryption inventory, data minimisation, and AI boundaries
- [`customer-held-keys.md`](customer-held-keys.md) — client-held KMS custody model
- [`offboarding.md`](offboarding.md) — erasure and AWS Backup retention (35–90 days)
- [`incident-response.md`](incident-response.md) — Notifiable Data Breaches and cultural harm response plan
- [`infra/aws/README.md`](../infra/aws/README.md) — AWS production controls in `ap-southeast-2`
