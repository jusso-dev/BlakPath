# Privacy Impact Assessment (APP / OAIC) & Indigenous Data Sovereignty Governance Charter

- **Status:** Draft for Community Governance & Independent Privacy Counsel Review (Issue `#43`)
- **Last updated:** 2026-10-14 (aligned with Go 1.26 + Vite React 19 + PostgreSQL 16 architecture)
- **Platform operator:** Yuma IT (BlakPath software platform, hosted in AWS `ap-southeast-2`, Sydney, Australia)
- **Data custodians:** Each participating Aboriginal Community Controlled Organisation (ACCO), Local Aboriginal Land Council, Prescribed Body Corporate (PBC), or local council administering Confirmation of Aboriginality (CoA)
- **Related documents:**
  [`privacy-architecture.md`](privacy-architecture.md) ·
  [`tenant-isolation.md`](tenant-isolation.md) ·
  [`audit-log-design.md`](audit-log-design.md) ·
  [`privacy-roles-and-training.md`](privacy-roles-and-training.md) ·
  [`incident-response.md`](incident-response.md) ·
  [`offboarding.md`](offboarding.md) ·
  [`subprocessors.md`](subprocessors.md) ·
  [`customer-held-keys.md`](customer-held-keys.md) ·
  [`key-escrow-runbook.md`](key-escrow-runbook.md) ·
  [`outlook-calendar-sync.md`](outlook-calendar-sync.md) ·
  [`adr/0002-tier2-client-side-encryption.md`](adr/0002-tier2-client-side-encryption.md)

> **Non-negotiable product invariant:** **BlakPath never determines, scores,
> ranks, predicts, infers, auto-approves, or auto-rejects Aboriginality.**
>
> There is no algorithm, model, heuristic, or automated rule anywhere in
> BlakPath that judges a person's identity or recommends an application outcome.
> Determination authority rests **solely and permanently with authorised humans**
> inside the relevant Aboriginal or Torres Strait Islander organisation or
> community-mandated council. Any proposed feature that could be interpreted as
> software making or influencing an identity determination is forbidden by
> design.

> **Plain-language notice:** This document is a thorough, honest technical and
> governance Privacy Impact Assessment (PIA) and Indigenous Data Sovereignty
> Charter prepared in line with the **Office of the Australian Information
> Commissioner (OAIC) Guide to Undertaking Privacy Impact Assessments**, the
> **Privacy Act 1988 (Cth)** (Australian Privacy Principles 1–13 and Part IIIC
> Notifiable Data Breaches), the **CARE Principles for Indigenous Data
> Governance**, and the **Maiam nayri Wingara (2018)** Australian Indigenous
> Data Sovereignty principles. It is **not legal advice**. Each custodian
> organisation remains responsible for confirming its own statutory duties
> (including applicable state or territory privacy and public records Acts) with
> its own legal counsel and community leadership.

---

## 1. Executive Summary & Scope

BlakPath is an open-source (`AGPL-3.0-only`) multi-tenant workspace built so
authorised Aboriginal and Torres Strait Islander organisations and councils can
receive Confirmation of Aboriginality (CoA) applications, hold sensitive
supporting evidence, manage genealogy and correspondence with cultural safety,
and record human determinations under strict Australian data residency
(`ap-southeast-2`).

Because Confirmation of Aboriginality records contain **sensitive information**
under section 6 of the _Privacy Act 1988_ (Cth) (racial or ethnic origin,
genealogy and kinship ties, identity documents, and community decisions), this
PIA evaluates every personal-information lifecycle stage in BlakPath:

1. **Public & applicant intake** (tenant-configured forms, privacy notice
   acknowledgement, optional applicant portal).
2. **Case management & genealogy** (applications, family links, deceased-person
   warnings, internal notes, optional client/person register).
3. **Evidence handling** (direct upload to S3 quarantine → ClamAV malware scan
   → encrypted evidence bucket).
4. **Committee meetings & determinations** (agendas, attendance, minutes,
   recorded human decisions, signed verifiable CoA certificates).
5. **Correspondence & cultural safety** (case letters, Sorry Business
   communication pauses, transactional email).
6. **Consent, rights & retention** (append-only consent ledger, APP 12 access
   exports, APP 13 corrections, legal-hold- and official-record-guarded erasure
   and disposal).
7. **Optional integrations** (per-org Entra ID OIDC SSO, SCIM 2.0, bilateral
   Microsoft Outlook Calendar sync, off-by-default read-only MCP/AI endpoint).
8. **Proposed Tier 2 client-side encryption** (`docs/adr/0002-tier2-client-side-encryption.md`,
   design-spike prototype only; not wired into production until governance
   sign-off).

### Custodian vs Operator Boundary

- **The Custodian Organisation (ACCO / Land Council / PBC / Council)** is the
  APP entity (or state/territory public-sector agency) that owns the
  relationship with applicants and community members, sets its own evidence and
  consent wording, grants staff roles, makes all CoA determinations, answers
  APP 12/13 requests, and controls its tenant encryption key custody mode.
- **Yuma IT (Platform Operator)** operates the BlakPath infrastructure and
  software in `ap-southeast-2` as a technical custodian/processor bound by the
  organisation's written agreement. Yuma IT has **zero authority** to interpret
  identity, contact applicants directly (unless instructed in writing by the
  custodian or compelled by law where the custodian cannot act), pool data
  across tenants, or train AI models on tenant data.

---

## 2. Honest Implementation Status: Verified in Code Today vs Remaining External Governance Gates

A credible PIA must never blur what is already built and tested with what still
requires external human, legal, or community governance sign-off.

### 2.1 Implemented & Verified in Code Today

| Control area                                           | Implemented & verified mechanism in BlakPath                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | Evidence / source reference                                                                                                                                                                                                                                   |
| ------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Multi-tenant DB isolation (`FORCE RLS`)**            | PostgreSQL `ENABLE` + `FORCE ROW LEVEL SECURITY` enabled across all **67** tenant base tables carrying `organisation_id`, enforcing `tenant_isolation` via transaction-local `app.org_id` (`public.blakpath_current_org_id()`). Backed by `TenantScope.WithTx` / `BeginTx`, static SQL scope-guard testing, 61 live cross-tenant HTTP probes across 23 domains, and live `NOBYPASSRLS` Postgres verification. _(Transparent operational note: cutting the production RDS runtime role over to `NOBYPASSRLS` requires migrating the remaining direct non-transaction read paths first — tracked in `docs/tenant-isolation.md` §7.)_                                                                           | `src/db/migrations/0062_fk_indexes_and_tenant_rls.sql`, `backend/internal/db/rls_test.go`, `backend/internal/db/scope_guard_test.go`, `backend/cmd/server/cross_tenant_test.go`, `docs/tenant-isolation.md`                                                   |
| **Per-tenant KMS CMK field encryption & S3 SSE-KMS**   | Inventoried sensitive columns (names, intake answers, genealogy notes, family links, rationales, correspondence, consents, rights requests, webhook secrets, OAuth tokens) are sealed with AES-256-GCM version-2 envelopes (`blakpath-aad-v2`) bound via AAD to `(organisationId, table, column, rowId)` under the tenant's KMS CMK. Evidence, quarantine, certificate, and export objects use S3 SSE-KMS with the tenant CMK (S3 Bucket Keys disabled so the tenant CMK ARN is recorded per object). Unavailable or revoked tenant keys fail closed (`423`/`503` `TENANT_KEY_UNAVAILABLE`) with zero plaintext fallback. Optional dual-control RSA-4096 key escrow is available for `Origin=EXTERNAL` keys. | `backend/internal/crypto/`, `backend/internal/tenantcrypto/`, `docs/privacy-architecture.md`, `docs/key-escrow-runbook.md`, `infra/aws/escrow-vault.example.yaml`                                                                                             |
| **Append-only hash-chained audit logs**                | Every sensitive action is written to `audit_events` inside an advisory-locked SHA-256 hash chain per tenant (plus separate platform chain for operator actions) with periodic integrity checkpoints. `beforeMeta`/`afterMeta` use an explicit allowlist plus a PII/secret denylist so applicant names, genealogy notes, evidence filenames, and secrets are never written into immutable audit payloads.                                                                                                                                                                                                                                                                                                     | `backend/internal/audit/`, `docs/audit-log-design.md`, `docs/audit-monthly-review.md`                                                                                                                                                                         |
| **Append-only Consent Ledger v2 with DB guards**       | `consent_records` captures subject/client, purpose, consent method, witness/guardian fields, immutable `wording_version`, `wording_sha256`, and KMS-sealed `wording_snapshot`. PostgreSQL trigger `blakpath_guard_consent_records()` rejects `TRUNCATE`, direct `DELETE` while the organisation exists, and `UPDATE` of any immutable grant field (permitting only legitimate ciphertext envelope re-wrapping on key rotation).                                                                                                                                                                                                                                                                              | `src/db/migrations/0054_consent_ledger_v2.sql`, `0060_schema_integrity_and_consent_guard.sql`, `0061_consent_trigger_rewrap_fields.sql`, `backend/internal/domains/governance/consents.go`                                                                    |
| **Sorry Business pauses & deceased-person warnings**   | Staff can pause all outbound correspondence, review alerts, decision letters, and meeting notices on an application using closed coded reasons (`sorry_business`, `family_request`, `administrative_hold`). Sending paths acquire `SELECT ... FOR SHARE` row locks on the application inside the transaction so concurrent Sorry Business pauses cannot be raced by in-flight outbound messages. Family links and evidence items support explicit deceased-person content warnings.                                                                                                                                                                                                                          | `src/db/migrations/0049_sorry_business_communication_pause.sql`, `0040_family_link_deceased.sql`, `0051_evidence_deceased_warning.sql`, `backend/internal/domains/correspondence/service.go`, `backend/internal/domains/applications/cultural_safety_test.go` |
| **APP 12 export, APP 13 correction & guarded erasure** | Rights-request register (`/rights-requests`) tracks access, correction, erasure, complaints, and consent withdrawal with 30-day civil-date targets and audited extensions. APP 12 subject-bundle PDF export (`backend/internal/pdf/bundle.go`) compiles a person's record cleanly. Erasure/anonymisation (`ExecuteRightsRequestErasure`) and retention sweeps enforce **legal-hold shields**, **official-record (`decided`/certificate) protection**, **two-person retention policy activation**, and **signed disposal authority checks** before any anonymisation or purge.                                                                                                                                | `backend/internal/domains/governance/rights_requests.go`, `retention.go`, `backend/internal/pdf/bundle.go`, `docs/records-disposal.md`                                                                                                                        |
| **Privacy-hardened bilateral Outlook Calendar sync**   | Optional per-user two-way Microsoft Graph sync seals `code_verifier`, OAuth tokens, and `deltaLink` under the tenant KMS CMK, redacts private Outlook events to `"Busy (Outlook)"`, prevents inbound Outlook deletions from deleting BlakPath committee meetings, and **explicitly excludes confidential committee minutes, notes, quorum notes, agenda items, and meeting packs** from outbound export (exporting only title, time, location, status, and static text `"Committee sitting scheduled in BlakPath"`).                                                                                                                                                                                         | `src/db/migrations/0059_outlook_calendar_sync.sql`, `backend/internal/domains/outlook/`, `docs/outlook-calendar-sync.md`                                                                                                                                      |
| **Fail-secure evidence scanning & strict browser CSP** | Evidence uploads land in a tenant-namespaced S3 quarantine bucket and must pass ClamAV `zINSTREAM` scanning in memory before promotion; scanner unavailability fails closed. The Go server enforces per-request cryptographic-nonce CSP (`script-src 'self' 'nonce-<n>' 'strict-dynamic'`, zero `'unsafe-inline'`/`'unsafe-eval'` in production) on the Vite React 19 SPA.                                                                                                                                                                                                                                                                                                                                   | `backend/internal/storage/`, `backend/internal/middleware/csp.go`, `backend/cmd/server/spa.go`, `docs/evidence-scanning-design.md`                                                                                                                            |
| **AI off by default & zero automated determination**   | `AI_FEATURES_ENABLED` and the platform `aiFeatures` flag default to `false`. Enabling MCP read-only tools requires both platform activation and a per-tenant step-up governance approval record (`ai_governance_approvals`) plus explicit `mcp:read` / `mcp:read-pii` scoped keys declaring purpose and destination. No code path scores, ranks, predicts, or decides Aboriginality.                                                                                                                                                                                                                                                                                                                         | `backend/internal/config/`, `docs/privacy-architecture.md`, `CONTRIBUTING.md`                                                                                                                                                                                 |

### 2.2 External Governance Gates Remaining Before Broad Rollout

Engineering controls alone cannot confer community legitimacy or legal
sign-off. Broad rollout to production communities and councils is gated on the
following **external, human governance acts**:

1. **Indigenous Data Sovereignty Governance Group Endorsement (Community Gate):**
   - Formal review and endorsement of this Charter (Section 5) by an Indigenous
     Data Sovereignty advisory / governance group representing participating
     communities and ACCOs.
   - Explicit community decision on the five open questions in
     [`docs/adr/0002-tier2-client-side-encryption.md`](adr/0002-tier2-client-side-encryption.md)
     (which data classes enter Tier 2 client-side encryption, acceptance of
     search/export/email trade-offs, whether declining escrow is permitted, and
     cultural-authority approval rules for grants).
2. **Independent External Privacy Counsel Review (Legal Gate):**
   - Legal review of this PIA against the _Privacy Act 1988_ (Cth) (including
     the 2024–2026 Privacy Act reform tranches such as automated-decision
     transparency), NSW PPIP Act / HRIPA, QLD Information Privacy Act, VIC
     Privacy and Data Protection Act, and applicable state/territory public
     records legislation.
   - Finalisation of the standard Custodian / Data Processing & Key Escrow
     Agreement (`#42`), including plain-language notice wording for the 35–90 day
     compliance-locked AWS Backup retention window (`docs/offboarding.md`).
3. **Community Co-Design & Assisted Cultural-Safety Validation (UX Gate):**
   - Facilitated review with Aboriginal and Torres Strait Islander staff,
     Elders, and accessibility reviewers (`docs/accessibility-acceptance.md`,
     `docs/assisted-review-guide.md`) validating Sorry Business pause flows,
     deceased-person warnings, trauma-aware correspondence language, consent
     wording clarity, and proposed Tier 2 unlock/recovery UX.
4. **Pre-Go-Live Operational & Security Assurance Gates:**
   - Named appointment and publication of the **Platform Privacy Officer** and
     **Platform Security Owner** (plus deputies) in
     [`docs/privacy-roles-and-training.md`](privacy-roles-and-training.md) and
     completion of mandatory privacy & cultural-safety training for all
     operators.
   - Independent penetration test (`#45`, [`docs/security-assurance-roadmap.md`](security-assurance-roadmap.md)),
     including independent cryptographic review of Tier 2 ECIES + RSA-4096
     escrow composition before Tier 2 is wired into production.
   - Completion of the `NOBYPASSRLS` production RDS runtime role cutover and
     recorded staging restore and escrow recovery drills.

---

## 3. Information Flows & Sensitive Information Inventory

### 3.1 High-Level Data Flow (`ap-southeast-2`, Sydney)

```mermaid
flowchart LR
  Browser["Applicant / Staff Browser<br/>(TLS 1.3, strict nonce CSP)"]
  GoAPI["Go 1.26 HTTP/SPA Server<br/>(ap-southeast-2, TenantScope, RBAC)"]
  PG["PostgreSQL 16<br/>(FORCE RLS on 67 tenant tables,<br/>AES-256-GCM field envelopes)"]
  KMS["AWS KMS (ap-southeast-2)<br/>(Per-tenant CMK / BYOK / XKS)"]
  S3Q["S3 Quarantine Bucket<br/>(SSE-KMS tenant CMK)"]
  Clam["ClamAV Worker<br/>(in-memory zINSTREAM scan)"]
  S3E["S3 Evidence & Certs<br/>(SSE-KMS tenant CMK)"]
  Redis["Redis / Asynq<br/>(IDs-only job payloads,<br/>not backed up)"]
  Email["Amazon SES (ap-southeast-2)<br/>(Transactional email)"]
  Outlook["Microsoft Graph (Optional)<br/>(Non-confidential calendar<br/>metadata only; zero minutes)"]

  Browser --> GoAPI
  Browser -->|"Presigned PUT (tenant prefix)"| S3Q
  GoAPI --> PG
  GoAPI --> KMS
  GoAPI --> Redis
  Redis --> Clam
  S3Q --> Clam
  Clam -->|"Clean only"| S3E
  Redis -->|"Decrypts message row<br/>in memory, then deletes"| Email
  GoAPI -.->|"Opt-in per user;<br/>minutes/notes excluded"| Outlook
```

### 3.2 Personal & Sensitive Information Inventory

| Data category                                 | Examples                                                                                            | Privacy Act classification                                               | Storage & protection                                                                                                                                                                                              | Retention & disposal                                                                                                            |
| --------------------------------------------- | --------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| **Identity & contact details**                | Applicant name, date of birth, phone, email, postal details, client register                        | Personal information (and linked to sensitive CoA context)               | Postgres `applications`, `clients`, `form_responses` — per-tenant KMS CMK field encryption (`blakpath-aad-v2`) + HMAC blind index for name/reference lookup                                                       | Tenant retention policy (min 30 days, two-person activation, signed disposal authority; legal-hold and official-record guarded) |
| **Aboriginality, community & genealogy data** | Community/Country connections, family links, relative names, genealogy notes, deceased status       | **Sensitive information** (s 6, racial or ethnic origin)                 | Postgres `family_links`, `applications.intake`, `application_notes` — per-tenant KMS CMK field encryption; _proposed_ optional Tier 2 browser-side encryption for restricted genealogy & Elder notes (`ADR 0002`) | Official records (`decided` applications) shielded unless a verified signed disposal authority authorises disposal              |
| **Supporting identity evidence**              | Scanned IDs, statutory declarations, letters of support, historical records                         | **Sensitive information**                                                | S3 quarantine → ClamAV in-memory scan → S3 evidence bucket under per-tenant SSE-KMS (`{organisation_id}/...`); never Tier 2 so malware scanning always fails closed                                               | Deleted across all S3 versions on authorised purge; 35–90 day immutable backup window disclosed in notices                      |
| **Determinations, minutes & certificates**    | Committee minutes, quorum records, decision rationales, signed CoA certificates                     | **Sensitive information** & official organisational record               | `decisions.rationale` KMS-sealed; CoA certificates signed via KMS with salted name/DOB verification hashes (`/verify` never prints applicant PII)                                                                 | Protected as `official_outcome`; certificates & decisions never altered by Outlook sync                                         |
| **Consent & rights records**                  | Consent purpose, wording snapshot/SHA-256, witness/guardian, withdrawal, APP 12/13/erasure requests | Personal & sensitive governance record                                   | `consent_records` (append-only DB guard trigger), `rights_requests` (PII fields KMS-sealed)                                                                                                                       | Append-only consent history; open rights requests freeze automated disposal on linked cases                                     |
| **Operational & audit metadata**              | User IDs, membership roles, action codes, timestamps, IP address, user-agent, SHA-256 chain hashes  | Technical & low-PII accountability metadata (zero applicant names/notes) | `audit_events` (append-only hash chain, allowlisted metadata + PII denylist), Redis (IDs-only, ephemeral, not backed up)                                                                                          | Archived as intact verified periods; never edited per-row                                                                       |

---

## 4. Australian Privacy Principles (APP 1–13) Assessment

| APP        | Principle summary                                                                    | BlakPath implemented controls (verified in code)                                                                                                                                                                                                                                                                                                                                                                                      | Custodian vs Operator obligations & remaining actions                                                                                                                                                                                                                                                                                                                                                                                                                            |
| ---------- | ------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **APP 1**  | Open and transparent management of personal information                              | Public in-app `/privacy` policy (`PrivacyPage.tsx`); public AGPL-3.0 source repository open for audit; published `docs/privacy-architecture.md`, `docs/subprocessors.md`, `docs/offboarding.md`, and `docs/privacy-roles-and-training.md`. Automated-decision transparency explicitly states BlakPath never makes automated determinations.                                                                                           | **Operator:** Publish named Platform Privacy Officer contact on `/privacy` before go-live. **Custodian:** Publish organisation-specific privacy policy and collection notices including 90-day backup retention disclosure.                                                                                                                                                                                                                                                      |
| **APP 2**  | Anonymity and pseudonymity                                                           | Public `/verify` checks confirm certificate authenticity without exposing holder PII or requiring login. Formal CoA determinations inherently require verified identity to issue a lawful confirmation, which falls under the APP 2.2(b) impracticability exception.                                                                                                                                                                  | **Custodian:** Document APP 2.2(b) impracticability in CoA privacy notice while allowing anonymous general enquiries outside formal applications.                                                                                                                                                                                                                                                                                                                                |
| **APP 3**  | Collection of solicited personal information (including s 3.3 sensitive information) | Tenant-configured forms (`organisation_settings.evidenceRequirements`) enforce data minimisation — BlakPath demands no fixed dossier. Form submission records privacy notice acknowledgement (`0050_form_response_notice_acknowledgement.sql`) and links into the append-only Consent Ledger v2 (`consent_records`).                                                                                                                  | **Custodian:** Ensure every custom form collects only information reasonably necessary for CoA functions and captures explicit, informed consent for sensitive information before collection.                                                                                                                                                                                                                                                                                    |
| **APP 4**  | Dealing with unsolicited personal information                                        | Unsolicited or misdirected attachments can be quarantined, rejected prior to case association, or tombstoned/purged by authorised staff with audited coded reasons.                                                                                                                                                                                                                                                                   | **Custodian:** Maintain operational procedure for staff to promptly assess and securely dispose of unsolicited personal information received by email/post before uploading.                                                                                                                                                                                                                                                                                                     |
| **APP 5**  | Notification of collection                                                           | Customisable organisation consent and collection wording (`organisation_settings.consentWording`, `wording_version`, `wording_sha256`, `wording_snapshot`) shown at intake and preserved verbatim against each consent record.                                                                                                                                                                                                        | **Custodian:** Ensure collection notices name the custodian's Tenant Privacy Officer, explain CoA purpose, disclose AWS `ap-southeast-2` hosting (and 90-day immutable backups), and explain access/correction/complaint pathways.                                                                                                                                                                                                                                               |
| **APP 6**  | Use or disclosure of personal information                                            | Strict RBAC (50 permissions across 11 system roles), separation of duties, and per-tenant isolation prevent cross-tenant or unauthorised secondary use. Sorry Business pauses (`FOR SHARE` locked) halt outbound correspondence. Outlook Calendar sync explicitly excludes confidential committee minutes, notes, and packs. AI/MCP is off by default and prohibited from identity determination.                                     | **Operator:** Never use tenant data for analytics, profiling, or model training. **Custodian:** Configure role assignments on least-privilege principles and document any external disclosure (e.g. verification checks) in consent wording.                                                                                                                                                                                                                                     |
| **APP 7**  | Direct marketing                                                                     | BlakPath performs **zero direct marketing**. No advertising SDKs, trackers, session replay, or marketing lists exist in the platform. Outbound email is strictly transactional workflow correspondence and honours Sorry Business pauses.                                                                                                                                                                                             | **Both:** Keep direct marketing permanently out of scope; prohibit third-party marketing/analytics scripts under CSP and `docs/adr/0002-tier2-client-side-encryption.md`.                                                                                                                                                                                                                                                                                                        |
| **APP 8**  | Cross-border disclosure of personal information                                      | All core infrastructure (PostgreSQL, S3 evidence & quarantine, KMS, Redis, EKS, SES, AWS Backup compliance vault) runs exclusively in **`ap-southeast-2` (Sydney, Australia)** (`docs/subprocessors.md`). AWS Backup vault denies cross-region copies.                                                                                                                                                                                | **Open check for optional tenant integrations:** When a tenant opts into **Microsoft Entra ID SSO** or **Microsoft Outlook Calendar sync**, authentication tokens or non-confidential calendar event titles/times traverse the tenant's Microsoft 365 tenancy (`login.microsoftonline.com` / `graph.microsoft.com`). Custodians enabling these optional features must verify their own Microsoft 365 tenant residency (Australian data boundary) and APP 8 contractual coverage. |
| **APP 9**  | Adoption, use, or disclosure of government-related identifiers                       | BlakPath mints non-sequential UUIDv7 internal IDs and tenant-local matter references (`applications.reference`). It does not adopt Medicare numbers, TFNs, Centrelink CRNs, or driver-licence numbers as system identifiers.                                                                                                                                                                                                          | **Custodian:** Instruct staff not to enter government-related identifiers into free-text reference labels; redact unnecessary ID numbers when collecting supporting evidence where permitted.                                                                                                                                                                                                                                                                                    |
| **APP 10** | Quality of personal information                                                      | Staff workflows support structured amendments, versioned optimistic concurrency on rights requests, recorded representative authorisations (`representative_authorisations`), and full audit attribution of every human update.                                                                                                                                                                                                       | **Custodian:** Verify accuracy of applicant and genealogy details with the applicant or authorised representative prior to final committee determination.                                                                                                                                                                                                                                                                                                                        |
| **APP 11** | Security of personal information & destruction/de-identification                     | Defence-in-depth: Postgres `FORCE RLS` (67 tables), per-tenant KMS CMK field encryption + S3 SSE-KMS, ClamAV fail-secure quarantine, Argon2id + WebAuthn/TOTP MFA + step-up auth, strict nonce CSP, zero standing privileged access (`docs/privileged-access-policy.md`), hash-chained audit logs, two-person retention activation, legal-hold/official-record guards, and crypto-shredding on offboarding (`docs/key-lifecycle.md`). | **Remaining actions:** Complete `NOBYPASSRLS` prod RDS runtime role cutover (`docs/tenant-isolation.md` §7), independent pentest (`#45`), and custodian disclosure of the 35–90 day compliance-locked AWS Backup retention window (and open decision on S3 backup vault CMK vs tenant CMK in `docs/privacy-architecture.md`).                                                                                                                                                    |
| **APP 12** | Access to personal information                                                       | Dedicated `/rights-requests` register tracks APP 12 requests with 30-day civil-date targets and audited extensions. Built-in **APP 12 subject-bundle PDF export** (`backend/internal/pdf/bundle.go`) packages the applicant's data cleanly for custodian review and release.                                                                                                                                                          | **Custodian:** Review exported bundles before release to redact third-party personal information (e.g. non-consenting relatives in genealogy notes) where required by APP 12.3. _Tier 2 note:_ If Tier 2 encryption is enabled later, custodian staff must decrypt Tier 2 notes in their browser to fulfil APP 12 requests — BlakPath holds ciphertext only.                                                                                                                     |
| **APP 13** | Correction of personal information                                                   | `/rights-requests` logs APP 13 correction requests, links them to the relevant application/client, enforces optimistic concurrency and coded refusal reasons (where applicable), and audits every human correction without silently altering official historical decisions.                                                                                                                                                           | **Custodian:** Where an applicant disputes a fact on a finalised record and the custodian declines to alter the historical decision, attach an audited statement/note of the requested correction in line with APP 13.3.                                                                                                                                                                                                                                                         |

---

## 5. Indigenous Data Sovereignty Governance Charter (CARE & Maiam nayri Wingara)

Privacy law (such as the Australian Privacy Principles) protects **individual**
personal information. Indigenous Data Sovereignty goes further: it recognises
the **collective right** of Aboriginal and Torres Strait Islander peoples and
organisations to govern the collection, ownership, custody, access, and use of
data about their peoples, communities, Country, and kinship — now and for
future generations.

BlakPath adopts both the global **CARE Principles for Indigenous Data
Governance** (GIDA, 2019) and the Australian **Maiam nayri Wingara Indigenous
Data Sovereignty Collective Principles** (2018) as binding design and governance
commitments.

### 5.1 CARE Principles Mapping

| CARE Principle               | Commitment in BlakPath                                                                                                                                                   | Concrete technical & governance implementation                                                                                                                                                                                                                                                                                                                                                                                                                         |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **C — Collective Benefit**   | Data ecosystems must be designed to serve community self-determination, equitable outcomes, and community-controlled governance — never extractive commercial profiling. | Open-source `AGPL-3.0-only` licence guarantees public inspectability and avoids proprietary vendor lock-in; zero data resale, zero cross-tenant pooling, zero AI training on community records; designed for ACCOs, Land Councils, PBCs, and community-mandated councils.                                                                                                                                                                                              |
| **A — Authority to Control** | Aboriginal and Torres Strait Islander peoples and organisations hold sovereign authority over their records, rules, workflows, and cryptographic keys.                   | Per-tenant KMS CMK / BYOK / XKS custody modes (`ADR 0001`, `docs/customer-held-keys.md`) let a custodian revoke platform access or crypto-shred its tenant independently; tenant-configured evidence requirements, consent wording, and retention authorities; proposed Tier 2 browser-side encryption (`ADR 0002`) places restricted genealogy/Elder notes beyond server readability entirely; **BlakPath never determines Aboriginality**.                           |
| **R — Responsibility**       | Platform operators must maintain transparent accountability, build respectful capacity, and prove how data is safeguarded on community terms.                            | Immutable SHA-256 hash-chained audit logs inspectable by each organisation (`docs/audit-monthly-review.md`); named Platform Privacy Officer and Platform Security Owner; mandatory privacy & cultural-safety training before operational access (`docs/privacy-roles-and-training.md`); zero standing access with 5-business-day break-glass post-use reviews (`docs/privileged-access-policy.md`); custodian-first breach notification (`docs/incident-response.md`). |
| **E — Ethics**               | Minimising harm, honouring cultural protocols, and prioritising community dignity outweigh technical convenience at every stage of the data lifecycle.                   | Sorry Business communication pauses with `FOR SHARE` database locking prevent distressing automated letters during bereavement; deceased-person content warnings protect staff and families; append-only Consent Ledger v2 proves informed consent; official-record and legal-hold guards prevent premature erasure of vital community history; WCAG 2.2 AA accessibility and plain respectful Australian English.                                                     |

### 5.2 Maiam nayri Wingara (2018) Principles Mapping

| Maiam nayri Wingara Principle                                                                                                     | How BlakPath upholds it                                                                                                                                                                                                                                                                                                                                  |
| --------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **1. Exercise control of the data ecosystem** _(creation, development, stewardship, analysis, dissemination, and infrastructure)_ | All hosting stays in `ap-southeast-2` (Australia); tenants control their own forms, consent wording, retention schedules, user roles, and KMS custody (including customer-owned CMK/XKS and opt-in dual-control escrow); complete offboarding export and verified crypto-shredding prevent lock-in (`docs/offboarding.md`).                              |
| **2. Data that is contextual and disaggregated**                                                                                  | Strict multi-tenant isolation (`FORCE RLS` + per-tenant KMS keys) guarantees one community's records are never merged into an undifferentiated national dataset; organisations define their own local terminology, guidance, and committee structures rather than conforming to a single homogenised template.                                           |
| **3. Data that is relevant and empowering**                                                                                       | Built specifically to reduce administrative burden on community staff while keeping 100% of cultural and identity judgement with Elders and authorised committees; trauma-aware UX, assisted usability reviews, and zero algorithmic scoring or gatekeeping.                                                                                             |
| **4. Data that is accountable to Indigenous peoples**                                                                             | Publicly auditable code (`AGPL-3.0-only`), monthly tenant audit-log reviews, independent security assurance (`docs/security-assurance-roadmap.md`), community oversight receiving every escrow release and annual drill report (`docs/key-escrow-runbook.md`), and governance sign-off gates before activating Tier 2 or any future optional AI tooling. |
| **5. Data that is protective and respects Indigenous individual and collective interests**                                        | Protects both individual privacy (APP 1–13, KMS encryption, APP 12/13 rights tooling) and collective cultural protocols (Sorry Business pauses, deceased-person warnings, restricted committee minutes excluded from Outlook sync, proposed Tier 2 zero-knowledge encryption for culturally restricted genealogy and Elder annotations).                 |

### 5.3 Governance Decision Authority & Hard Prohibitions

1. **Custodian Organisation Exclusive Authority:**
   - All Confirmation of Aboriginality determinations, appeals, and revocations.
   - Evidence requirements, consent wording, staff role assignments, Sorry
     Business pauses, legal holds, disposal authority sign-offs, and key
     custody / escrow opt-in decisions.
   - Direct communication with applicants and community members (including
     Notifiable Data Breach notifications).
2. **Indigenous Data Sovereignty Governance Group Authority (Oversight Gate):**
   - Endorsing or revising this Charter and approving Tier 2 eligible data
     classes, feature-loss trade-offs, and escrow opt-out rules (`ADR 0002`).
   - Reviewing any proposal that expands optional non-determinative AI/MCP
     capabilities (which remain off by default and permanently barred from
     identity determination).
   - Receiving all key-escrow release reports, annual escrow drill reports, and
     SEV1/SEV2 privacy-incident post-incident reviews.
3. **Permanent Hard Prohibitions on Yuma IT (Platform Operator):**
   - **Never** build, deploy, or enable any feature that determines, scores,
     ranks, predicts, infers, auto-approves, or auto-rejects Aboriginality.
   - **Never** train, fine-tune, evaluate, or prompt external or internal AI/ML
     models using tenant records, genealogy, evidence, or determinations.
   - **Never** aggregate, sell, licence, publish, or share tenant personal or
     cultural data across organisations or with third parties.
   - **Never** weaken `ap-southeast-2` Australian data residency or add a
     sub-processor without 30 days' written advance notice (`docs/subprocessors.md`).

---

## 6. Privacy & Cultural-Safety Risk Register

| Risk ID    | Risk description                                                                           | Inherent risk     | Implemented controls (verified today)                                                                                                                                                                                                                         | Residual risk                                    | Remaining governance / operational action                                                                                                                           |
| ---------- | ------------------------------------------------------------------------------------------ | ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **PIA-01** | Cross-tenant data exposure between organisations sharing one deployment                    | Critical          | `organisation_id NOT NULL` + FK, `TenantScope`, static SQL scope guard, 61 live cross-tenant HTTP probes, Postgres `ENABLE + FORCE RLS` on all 67 tenant tables, per-tenant KMS CMK encryption & S3 prefixes                                                  | Low                                              | Complete `NOBYPASSRLS` production RDS runtime role cutover (`docs/tenant-isolation.md` §7) before production tenant onboarding.                                     |
| **PIA-02** | Operator or compromised app pod reading restricted genealogy or Elder notes in memory      | High              | Zero standing access + JIT MFA elevation (`docs/privileged-access-policy.md`), KMS CMK per tenant, strict nonce CSP, audit-log PII denylist                                                                                                                   | Medium (Tier 1) / Low (Tier 2)                   | Seek Governance Group sign-off on `ADR 0002` Tier 2 client-side encryption, pass `#45` cryptographic review, then wire Tier 2 for endorsed classes.                 |
| **PIA-03** | Automated or accidental correspondence sent to a family during Sorry Business              | High              | Sorry Business pause flag (`sorry_business`), checked across reviews, decisions, meetings, and correspondence under `SELECT ... FOR SHARE` row locks                                                                                                          | Low                                              | Validate pause/resume copy and visibility during assisted community usability review (`docs/assisted-review-guide.md`).                                             |
| **PIA-04** | Premature or unlawful destruction of official CoA records or records under legal hold      | High              | Legal holds cascade across application, evidence, form responses, notes, and family links; `official_outcome` protection; two-person retention policy activation; signed disposal authority verification; append-only consent & audit logs                    | Low                                              | External legal counsel to confirm state/territory Public Records Act disposal class templates (`docs/records-disposal.md`).                                         |
| **PIA-05** | Erased personal information persisting in compliance-locked AWS Backup snapshots           | Medium            | Compliance-locked `ap-southeast-2` vault prevents ransomware deletion (min 35 days, max 90 days); Redis is not backed up; crypto-shredding renders DB tenant-CMK ciphertexts unreadable upon CMK deletion                                                     | Medium                                           | Include clear 90-day backup-expiry wording in custodian privacy notices (`docs/offboarding.md`); resolve open S3 backup vault CMK decision (`infra/aws/README.md`). |
| **PIA-06** | Confidential committee minutes or genealogy leaking through optional Outlook Calendar sync | High              | Outbound Outlook sync queries only meeting title, times, location, status, and static description `"Committee sitting scheduled in BlakPath"`; minutes, notes, quorum notes, agendas, and packs are never queried or sent; OAuth tokens are tenant-KMS-sealed | Low                                              | Custodians enabling optional Outlook sync or Entra SSO confirm their own Microsoft 365 Australian data residency under APP 8.                                       |
| **PIA-07** | Permanent data loss if all staff lose Tier 2 unlock keys (once Tier 2 is built)            | High (for Tier 2) | Dual-method enrolment guidance (WebAuthn PRF passkey + distinct passphrase), out-of-band joiner re-grant, and opt-in dual-control RSA-4096 key escrow (`#123`, verified in `tests/unit/tier2-prototype.test.ts`)                                              | Low (with escrow) / Accepted by policy (without) | Governance Group to decide whether declining Tier 2 escrow is permitted (`ADR 0002` open question #3).                                                              |
| **PIA-08** | Software drift toward automated identity scoring or AI overreach                           | Critical          | Hard architectural prohibition, `AI_FEATURES_ENABLED=false` default, step-up `ai_governance_approvals` gate, public `AGPL-3.0-only` code auditability, and contribution rule (`CONTRIBUTING.md`)                                                              | Very Low                                         | Maintain prohibition in Charter, CODEOWNERS review, and Governance Group oversight for any future feature touching AI/MCP.                                          |

---

## 7. Incident Response, Breach Notification & Review Cadence

- **Notifiable Data Breaches (Commonwealth Part IIIC NDB & state MNDB):**
  Assessed and managed under [`docs/incident-response.md`](incident-response.md).
  Yuma IT notifies affected custodian Tenant Privacy Officers promptly upon
  confirming a suspected or actual unauthorised access/disclosure event,
  provides forensic and audit-chain evidence, and supports the custodian's
  statutory OAIC / state regulator (IPC NSW, OIC QLD, OVIC VIC) assessment.
  Yuma IT never contacts community members directly unless instructed in writing
  by the custodian.
- **Review cadence:** This PIA and Governance Charter must be reviewed:
  1. **Before initial broad production rollout** (all sign-offs in Section 8
     completed);
  2. **Annually** alongside the privileged-access review, restore drill, and
     escrow recovery drill; and
  3. **Before shipping any material change** affecting sensitive information
     collection, encryption custody (including wiring Tier 2 into production),
     sub-processors, cross-border flows, or optional AI/integration endpoints.

---

## 8. Pre-Rollout Governance & Legal Sign-Off Record

Broad rollout to production Aboriginal and Torres Strait Islander organisations
and councils requires completion of every sign-off row below:

| Review role                                      | Reviewer / body                                               | Scope of endorsement                                                                                                          | Status                      | Date & reference |
| ------------------------------------------------ | ------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------- | --------------------------- | ---------------- |
| **Indigenous Data Sovereignty Governance Group** | _Community governance representatives (to be convened)_       | Endorsement of Charter (Section 5), cultural-safety controls, and `ADR 0002` Tier 2 eligible classes & escrow rules           | Pending external review     | _TBD_            |
| **Independent Privacy Counsel**                  | _External Australian privacy lawyer_                          | APP 1–13, Part IIIC NDB, state public-sector privacy alignment, custodian agreement (`#42`), and 90-day backup notice wording | Pending external review     | _TBD_            |
| **Community Co-Design / Assisted Review**        | _Aboriginal & Torres Strait Islander staff / Elder reviewers_ | Validation of Sorry Business flows, deceased warnings, consent wording, WCAG 2.2 AA, and Tier 2 UX                            | Pending external review     | _TBD_            |
| **Platform Privacy Officer (Yuma IT)**           | _Named appointee (`docs/privacy-roles-and-training.md`)_      | Operational alignment, sub-processor register, privacy training completion, and `/privacy` publication                        | Pending go-live appointment | _TBD_            |
| **Platform Security Owner (Yuma IT)**            | _Named appointee (`docs/privacy-roles-and-training.md`)_      | `NOBYPASSRLS` prod cutover, independent pentest (`#45`), and staging restore/escrow drills                                    | Pending pre-go-live gates   | _TBD_            |
