# Incident response and Notifiable Data Breaches (NDB) plan

> **Foundational invariant:** BlakPath never determines Aboriginality. It does not
> score, rank, predict, infer, auto-approve, or auto-reject identity. Incident
> containment, forensic recovery, and breach remediation must never alter, fabricate,
> or automatically decide any application, genealogy link, or Confirmation of
> Aboriginality (CoA) determination.

This plan governs security and privacy incident response for BlakPath deployments
in `ap-southeast-2` (Sydney, Australia). It covers Commonwealth Notifiable Data
Breaches obligations, state and territory schemes applicable to council and public
sector tenants, and the **cultural harm and Elder/community notification protocol**
specific to Aboriginal and Torres Strait Islander identity, genealogy, and CoA
records.

> This plan is an operational and governance reference, not legal advice. Each
> participating organisation (Aboriginal Community Controlled Organisation,
> Land Council, Prescribed Body Corporate, or local council) remains the APP entity
> or public sector custodian responsible for confirming its statutory obligations
> with its own legal counsel.

## 1. Scope and custodial responsibility

BlakPath is operated by **Yuma IT** (platform operator) on behalf of participating
organisations (tenants).

- **Tenant organisation (data custodian / APP entity / public sector agency):**
  Retains legal custody and control of its CoA applications, genealogy/family links,
  supporting evidence, correspondence, certificates, consent ledger, and tenant
  encryption key (where customer-held). Decides statutory breach notifications to
  regulators and affected individuals/communities.
- **Platform operator (Yuma IT):** Operates the `ap-southeast-2` infrastructure,
  detects platform-level and security incidents, contains infrastructure threats,
  preserves forensic evidence, and notifies affected tenant organisations without
  undue delay. The platform operator **never** contacts community members or
  applicants directly unless explicitly instructed and legally authorised by the
  custodian organisation (or compelled by law where the organisation cannot act).
- **Customer-held key revocation:** An organisation using a customer-held KMS CMK
  may unilaterally disable its key or revoke its grant at any time to force an
  immediate fail-closed halt on reads and background jobs
  ([`key-lifecycle.md`](key-lifecycle.md)).

## 2. Roles and responsibilities

### Platform operator (Yuma IT)

| Role                          | Primary responsibility                                                                        | Deputy / backup                       |
| ----------------------------- | --------------------------------------------------------------------------------------------- | ------------------------------------- |
| **Platform Incident Lead**    | Declares severity, commands technical containment, owns timeline and tenant advisory sign-off | Deputy Platform Incident Lead         |
| **Security & Forensics Lead** | Preserves evidence, verifies audit hash chains & external anchors, analyses CloudTrail/KMS    | Senior Security Engineer              |
| **Infrastructure & Key Lead** | Isolates workloads/EKS pods, manages KMS/backup isolation, coordinates isolated restore       | Platform SRE / Cloud Engineer         |
| **Comms & Legal Liaison**     | Coordinates tenant notifications, external regulator/ACSC support, and legal privilege        | Platform Governance / Operations Lead |

### Tenant organisation (custodian)

| Role                                 | Primary responsibility                                                                        | Deputy / backup                             |
| ------------------------------------ | --------------------------------------------------------------------------------------------- | ------------------------------------------- |
| **Tenant Incident Lead**             | Privacy Officer / CEO / Organisation Administrator; owns statutory assessment & notifications | Deputy Privacy Officer / Operations Manager |
| **Cultural Safety & Elders Liaison** | Assesses cultural harm, checks Sorry Business protocols, guides Elder & community engagement  | Delegated Elder / Board Cultural Advisor    |
| **Records & Legal Counsel**          | Confirms applicable Commonwealth/state scheme, approves regulator statements and legal holds  | External Privacy / Public Sector Counsel    |

### Platform-to-tenant handoff

1. **Detection & triage (Platform):** Platform Incident Lead assigns initial
   severity (SEV1–SEV4) and starts containment.
2. **Early tenant advisory (Platform → Tenant):** Platform notifies the Tenant
   Incident Lead (and Deputy if unreachable) within **4 hours** for SEV1 and
   **24 hours** for SEV2 — even if root cause analysis is still in progress.
3. **Joint containment:** Tenant decides whether to pause public forms, suspend
   affected staff accounts, place legal holds, or disable its customer-held CMK.
4. **Statutory assessment & notification (Tenant, supported by Platform):**
   Platform supplies technical facts, forensic logs, and encryption status; Tenant
   leads the 30-day assessment, cultural safety review, regulator filing, and
   individual/community notification.

## 3. Severity scale (SEV1–SEV4)

| Severity | Classification | Examples in BlakPath                                                                                                                                                                                                                                                              | Acknowledge    | Containment target  | Tenant update cadence                  |
| -------- | -------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------- | ------------------- | -------------------------------------- |
| **SEV1** | Critical       | Confirmed cross-tenant data exposure; `audit_integrity_failure` with confirmed divergence; unauthorised decryption/exfiltration of CoA, genealogy, or evidence; compromise of platform/tenant KMS, EKS control plane, or break-glass bypass; active ransomware/destructive attack | 15 minutes     | Immediate (< 1 h)   | Every 2 hours (initial notice <= 4 h)  |
| **SEV2** | High           | Single-tenant unauthorised access or account/session compromise; uncontained malware promotion bypassing ClamAV; confirmed exposure of staff/applicant metadata requiring NDB assessment; unauthorised break-glass misuse                                                         | 30 minutes     | < 4 hours           | Every 6 hours (initial notice <= 24 h) |
| **SEV3** | Medium         | Contained misconfiguration with no confirmed unauthorised access; anomalous audit activity under investigation; sustained degradation of a security control (e.g. `clamav_unavailable` > 24 h or `clamav_signature_age` > 48 h unresolved)                                        | 4 hours        | < 24 hours          | Daily until closed                     |
| **SEV4** | Low            | Near-miss, false-positive security alert, minor policy lapse with zero data exposure, or low-impact operational defect                                                                                                                                                            | 1 business day | Next planned window | On resolution                          |

Any incident involving **suspected or confirmed unauthorised access to, disclosure
of, or loss of personal or cultural/genealogy information** must be triaged at
**SEV2 or higher** until investigation confirms no personal information was affected.

## 4. Statutory data breach schemes

### 4.1 Commonwealth Notifiable Data Breaches (NDB) scheme

Applies to APP entities under the **Privacy Act 1988 (Cth) Part IIIC** (including
private-sector organisations, ACCOs/CATSI corporations meeting Privacy Act criteria,
and Australian Government agencies).

- **Eligible data breach (s 26WE):** Unauthorised access to, unauthorised disclosure
  of, or loss of personal information (where unauthorised access/disclosure is likely
  to occur) that a reasonable person would conclude is **likely to result in serious
  harm** to any of the individuals to whom the information relates.
- **30-day assessment window (s 26WH):** When there are reasonable grounds to
  suspect an eligible data breach, the entity must carry out a reasonable and
  expeditious assessment and take all reasonable steps to complete it **within 30
  calendar days** of becoming aware of the grounds for suspicion.
- **Remedial action exception (s 26WF):** If effective remedial action (for example,
  proving ciphertext remained unreadable because the tenant CMK was never exposed or
  was revoked before decryption) prevents serious harm before access/disclosure, the
  breach may not be an eligible data breach. Document the technical proof in the
  decision record.
- **Mandatory notification (s 26WK–26WL):** As soon as practicable after forming
  reasonable grounds to believe an eligible data breach has occurred:
  1. Prepare a statement and lodge it with the **Office of the Australian Information
     Commissioner (OAIC)** via the OAIC NDB portal.
  2. Notify affected individuals (or individuals at risk of serious harm), or if
     impracticable, publish the statement prominently on the organisation's website
     and take reasonable steps to publicise it.
- **Cross-entity breaches (s 26WJ):** Where both the platform operator and a tenant
  hold the affected information, only one entity needs to assess and notify; by
  agreement, the **tenant organisation (custodian)** leads assessment and notification
  with full technical assistance from Yuma IT.

### 4.2 State and territory schemes for council and public sector tenants

Local councils, statutory land councils, and state public sector bodies are generally
governed by state or territory privacy legislation rather than the Commonwealth
Privacy Act. Confirm the applicable statute with tenant legal counsel immediately on
SEV1/SEV2 triage:

| Jurisdiction            | Legislation & regulator                                                                                                                                                                                                                                                                                                                                                                                                      | Key obligations for council / public sector tenants                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **New South Wales**     | **Privacy and Personal Information Protection Act 1998 (NSW) Part 6A** — Mandatory Notification of Data Breach (MNDB) Scheme; **Information and Privacy Commission NSW (IPC NSW)**                                                                                                                                                                                                                                           | Applies to NSW public sector agencies including local councils. Immediate containment; assessment within **30 calendar days** (extensions must be notified to the Privacy Commissioner with reasons); notify **NSW Privacy Commissioner** and affected individuals as soon as practicable; maintain an internal **data breach register** and publish a **public notification register** entry (for at least 12 months) where direct notification is not reasonably practicable; follow the council's published **Data Breach Policy**.  |
| **Queensland**          | **Information Privacy Act 2009 (Qld) Chapter 3A** — Mandatory Notification of Data Breach (MNDB) Scheme; **Office of the Information Commissioner (OIC) Queensland**                                                                                                                                                                                                                                                         | Applies to Queensland public sector agencies and local governments (local government commencement under Qld IP Act reforms). Immediate containment and mitigation; **30-day** assessment window (extension notice required to OIC Qld); notify **OIC Queensland** and affected individuals where an eligible data breach is likely to result in serious harm; maintain the agency's **data breach register** and published **data breach policy**.                                                                                      |
| **Victoria**            | **Privacy and Data Protection Act 2014 (Vic) (PDP Act)** & **Victorian Protective Data Security Framework (VPDSF)**; **Office of the Victorian Information Commissioner (OVIC)**                                                                                                                                                                                                                                             | Applies to Victorian public sector organisations and local councils (IPPs; Health Records Act 2001 (Vic) for health information). Under **VPDSF / VPDSS**, Victorian public sector bodies must notify **OVIC** of information security incidents that compromise the confidentiality, integrity, or availability of public sector information (particularly incidents rated Moderate/Significant or higher under the Victorian protective data security standards) and follow OVIC guidance on notifying affected individuals promptly. |
| **Other jurisdictions** | **ACT** (Information Privacy Act 2014 — OAIC acts as ACT Privacy Commissioner), **WA** (Privacy and Responsible Information Sharing Act 2024 — Office of the Information Commissioner WA), **SA** (Information Privacy Principles Instruction / Privacy Committee of SA), **Tas** (Personal Information Protection Act 2004 — Ombudsman Tasmania), **NT** (Information Act 2002 — Office of the Information Commissioner NT) | Check jurisdiction-specific breach notification directives, state cyber security centres, and local government minister/integrity reporting rules with tenant legal counsel.                                                                                                                                                                                                                                                                                                                                                            |

> **Dual-scheme note:** If a single incident affects multiple BlakPath tenants across
> jurisdictions (for example, a Commonwealth-regulated ACCO and a NSW local council),
> each affected organisation must assess and notify under **its own** applicable
> statutory scheme. Yuma IT supplies a tailored technical factual pack to each
> affected tenant without disclosing any other tenant's identity or records.

## 5. Cultural harm, Elder & community notification protocol

Confirmation of Aboriginality (CoA) and genealogy records carry **distinct cultural,
relational, and community harms** that standard financial or identity-theft breach
frameworks fail to capture.

### 5.1 Recognising cultural harm in serious-harm assessments

When assessing "serious harm" (s 26WG Privacy Act 1988 or state equivalent), the
assessment **must** explicitly evaluate cultural and community harm alongside
financial, physical, and psychological harm:

- **Genealogy and family-link sensitivity:** Unauthorised exposure of family trees,
  parentage, kinship ties, adoption/removal histories, or Stolen Generations records
  can cause profound distress, family conflict, or lateral violence.
- **Sorry Business and deceased-person protocols:** Names, images, or records of
  deceased community members exposed outside cultural-safety warnings violate
  cultural law and cause severe grief.
- **Identity and community standing:** Unauthorised disclosure of pending, refused,
  or disputed CoA applications or committee rationales can expose applicants to
  harassment, discrimination, or community harm.
- **Safety of vulnerable people:** Contact details, locations, or family links may
  endanger children, Elders, or people experiencing domestic or family violence.
- **Indigenous Data Sovereignty:** Loss of community control over community-held
  records breaches CARE Principles (Collective Benefit, Authority to Control,
  Responsibility, Ethics) even if data is not publicly posted.

### 5.2 Cultural safety rules during incident response

1. **Engage the Cultural Safety & Elders Liaison immediately** on any SEV1 or SEV2
   incident involving application, genealogy, evidence, correspondence, or
   certificate records.
2. **Check Sorry Business status before any outreach:** Never send automated or
   bulk breach-notification emails into a community observing Sorry Business or to
   cases with an active communication pause. Coordinate timing, wording, and
   delivery channel (in-person, phone, Elder-mediated, or plain-English letter)
   with the tenant organisation.
3. **Zero PII or genealogy in technical tickets:** Never copy applicant names,
   family-link names, deceased-person names, supporting evidence, or committee
   rationales into incident channels, Jira/GitHub tickets, emails, or external
   forensic requests. Reference only opaque UUIDs and record counts.
4. **Community-first communication:** Where a breach affects a wider community or
   multiple families, brief Elders, Board/Council leadership, and community
   liaisons **before** any public notice or media statement is published, so
   community members hear from trusted people first.
5. **Trauma-informed support:** Every individual/community notification must offer
   culturally safe support pathways — including the organisation's designated
   support contact, **13YARN (13 92 76)** (24/7 crisis support run by Aboriginal
   and Torres Strait Islander people), Link-Up (where family-history records are
   affected), and **IDCARE (1800 595 160)** for identity-document misuse.

## 6. Incident response workflow

```mermaid
flowchart LR
  D["1. Detect & Triage<br/>(SEV1-SEV4)"] --> C["2. Contain & Preserve<br/>(Isolate, Snapshot, Audit Lock)"]
  C --> A["3. Investigate & Assess<br/>(30-Day Clock + Cultural Harm)"]
  A --> N["4. Notify<br/>(Tenant, Elders, Regulators, Individuals)"]
  N --> R["5. Eradicate & Recover<br/>(Isolated Restore, Key Check)"]
  R --> P["6. Post-Incident Review<br/>(Blameless PIR & Control Updates)"]
```

1. **Detect & triage:** Alerts may originate from CloudWatch
   (`infra/aws/operational-alerts.example.yaml`, e.g. `audit_integrity_failure`,
   `key_health_state_change`), GuardDuty / Security Hub, Cloudflare/AWS WAF,
   tenant report, or private vulnerability report ([`SECURITY.md`](../SECURITY.md)).
   Assign Incident Lead and severity immediately.
2. **Contain without destroying evidence:**
   - Rotate compromised sessions/credentials, revoke API/MCP/SCIM tokens, or
     temporarily restrict WAF/ingress rules.
   - For active single-tenant compromise, coordinate with the tenant to revoke or
     disable its CMK (`organisation_keys`) so reads fail closed within the data-key
     cache TTL ([`key-lifecycle.md`](key-lifecycle.md)).
   - Never delete, update, or "repair" `audit_events` or
     `audit_integrity_checkpoints` rows.
   - Follow [`operations-runbook.md`](operations-runbook.md) for specific alert
     procedures (`audit_integrity_failure`, `clamav_unavailable`, backup failure).
3. **Preserve evidence** (see Section 7 checklist).
4. **Investigate & run 30-day NDB + cultural harm assessment** (see Section 8 form).
5. **Notify** tenant leadership, Elders/Cultural Safety Liaison, applicable
   regulators, and affected individuals using the Section 9 templates.
6. **Recover safely:** If a restore is required, restore only into an **isolated
   target** in `ap-southeast-2`, verify every audit chain against external anchors,
   re-apply post-recovery-point audited deletions ([`offboarding.md`](offboarding.md)),
   and re-establish tenant KMS grants before cutover.
7. **Post-incident review:** Complete the Section 10 PIR within 10 business days of
   closure for SEV1/SEV2 incidents.

## 7. Evidence preservation checklist

Keep **all** forensic artefacts inside **`ap-southeast-2`**, encrypted under a
dedicated incident KMS key, with access restricted to named forensics personnel.
Record UTC timestamps and SHA-256 digests for every exported artefact.

- [ ] **Incident log started:** Open a restricted incident record using opaque IDs
      only (no applicant PII, genealogy, evidence content, bearer links, or secrets).
- [ ] **Audit hash-chain state preserved:**
  - [ ] Capture current `audit_events` head hash and `audit_integrity_checkpoints`
        rows for the affected tenant chain(s) and the platform chain (read-only;
        **never** edit, delete, or truncate audit tables).
  - [ ] Retrieve corresponding daily signed chain-head anchors from
        `S3_BUCKET_AUDIT_ANCHORS` (`audit-anchors/{chainId}/{yyyy-mm-dd}.json`,
        protected by S3 Object Lock compliance retention and signed by
        `AUDIT_ANCHOR_SIGNING_KEY_ID`).
  - [ ] Run full-chain verification (`verifyChain`) against an isolated snapshot to
        pinpoint the first divergent event if `audit_integrity_failure` fired.
- [ ] **Database & backup snapshots preserved:**
  - [ ] Take a manual, KMS-encrypted RDS snapshot in `ap-southeast-2` tagged with
        the incident ID (do not overwrite or shorten `blakpath-production` AWS
        Backup vault compliance-locked recovery points).
  - [ ] Record RDS snapshot ARN, creation timestamp, and parameter group state.
- [ ] **AWS CloudTrail logs preserved:**
  - [ ] Preserve management events and S3 data events (evidence & quarantine
        buckets) from the multi-region CloudTrail trail encrypted with
        `alias/blakpath-security-logs` (stored in `ap-southeast-2`).
  - [ ] Query for unexpected IAM role assumptions, EKS Pod Identity anomalies, S3
        `GetObject` / `CopyObject` / `ListBucket` calls, and cross-region activity.
- [ ] **AWS KMS logs preserved:**
  - [ ] Extract CloudTrail KMS events (`GenerateDataKey`, `Decrypt`, `Encrypt`,
        `Sign`, `CreateGrant`, `RevokeGrant`, `DisableKey`, `ScheduleKeyDeletion`)
        for affected tenant CMK(s), `PLATFORM_KMS_KEY_ARN`,
        `AUDIT_ANCHOR_SIGNING_KEY_ID`, and certificate signing keys.
  - [ ] Confirm whether encryption contexts (`{org_id, purpose}`) matched expected
        workload roles (`blakpath-web`, `blakpath-worker`) or showed unauthorised
        principal usage.
- [ ] **Application, worker & EKS logs preserved:**
  - [ ] Export relevant time-bounded structured JSON logs from CloudWatch Logs
        (`ap-southeast-2`) for web and worker pods (preserving `requestId`,
        `correlationId`, `signal`, and HTTP status codes).
  - [ ] Export EKS control-plane audit logs from `/aws/eks/<cluster>/cluster`
        (API server, authenticator, audit logs).
  - [ ] Capture Security Hub (FSBP / CIS), GuardDuty (S3/RDS/EKS), and AWS Config
        timeline snapshots.
- [ ] **Edge, WAF & storage metadata preserved:**
  - [ ] Export AWS WAFv2 and (if enabled) Cloudflare WAF/rate-limit/edge access
        logs for the incident window.
  - [ ] Record S3 object version IDs, SSE-KMS key IDs, and bucket access metadata
        without downloading decrypted applicant files unless legally required for
        scope confirmation.
- [ ] **Break-glass & auth artefacts preserved:**
  - [ ] Export `break_glass_requests` records, session metadata, MFA/passkey
        events, and recent `organisation_keys` status changes.

## 8. 30-day NDB assessment form & decision record template

Complete one record per affected organisation (custodian). Store in the
organisation's restricted governance archive — never in a public repository.

```markdown
# Data Breach Assessment & Decision Record

## 1. Incident & statutory clock

- **Incident ID:** INC-YYYY-NNNN
- **Affected Organisation (Custodian / APP Entity):** [Organisation legal name]
- **Organisation ID (opaque UUID):** [uuid]
- **Jurisdiction & Applicable Scheme(s):** [ ] Commonwealth Privacy Act Part IIIC [ ] NSW MNDB (PPIP Act Part 6A) [ ] Qld MNDB (IP Act Ch 3A) [ ] Vic OVIC (PDP Act / VPDSF) [ ] Other: [specify]
- **Date/Time Breach Occurred (UTC & AEST/AEDT):** [YYYY-MM-DD HH:MM]
- **Date/Time Grounds to Suspect Formed (Day 0):** [YYYY-MM-DD HH:MM]
- **30-Day Statutory Assessment Deadline:** [Day 0 + 30 calendar days]
- **Platform Incident Lead:** [Name, role]
- **Tenant Incident Lead:** [Name, role]
- **Cultural Safety & Elders Liaison:** [Name, role]

## 2. Factual summary & affected records

- **Incident Category:** [ ] Unauthorised access [ ] Unauthorised disclosure [ ] Loss of information [ ] Integrity tampering
- **Summary of What Happened (no PII):** [Concise technical chronology]
- **Affected Record Categories (check all that apply):**
  - [ ] CoA application intake / personal details
  - [ ] Genealogy / family links (including deceased-person records: Yes / No)
  - [ ] Supporting evidence documents (S3 objects)
  - [ ] Committee deliberations / decisions / rationales
  - [ ] Issued certificates / verification records
  - [ ] Correspondence letters / emails
  - [ ] Consent ledger / representative authorisations
  - [ ] Staff / user account & authentication metadata
  - [ ] Audit trail (`audit_events` — note: contains IP/user-agent, not file payloads)
- **Estimated Count of Affected Individuals / Families:** [Number or range]
- **Encryption & Key Custody Verification:**
  - Were affected fields/objects encrypted under the tenant CMK? [Yes / No / Partial]
  - Was the tenant CMK or an authorised session/workload role compromised? [Yes / No]
  - Evidence reference (CloudTrail / KMS log digest): [Reference ID]

## 3. Containment & remedial action (s 26WF / equivalent)

- **Containment Actions Taken & Timestamps:** [List]
- **Technical Proof of Remedial Effectiveness:** [e.g. key revoked prior to decrypt; recipient confirmed deletion + verification]
- **Did remedial action prevent unauthorised access/disclosure or serious harm?** [Yes / No / Uncertain]

## 4. Serious harm & cultural harm assessment (s 26WG + Section 5)

- **Sensitivity of Information:** [High — Indigenous identity/genealogy/sensitive personal information]
- **Persons Who Obtained or Could Obtain Information:** [Internal / External / Unknown / Public]
- **Likelihood of Harm (financial, physical, psychological, reputational):** [Low / Medium / High — rationale]
- **Cultural & Community Harm Assessment (Cultural Safety Liaison input):**
  - Deceased-person / Sorry Business impact: [Detail]
  - Kinship, family safety, or community trust impact: [Detail]
  - Active Sorry Business communication pauses on affected cases: [Yes / No]
- **Overall Assessment — Is serious harm likely to any affected individual?** [Yes / No]

## 5. Formal human decision

- **Determination:**
  - [ ] **Eligible / Notifiable Data Breach** — notify regulator(s) and affected individuals/community
  - [ ] **Remedial Action Prevented Serious Harm** — no statutory notification required (document rationale)
  - [ ] **Not an Eligible Data Breach** — no unauthorised access/disclosure/loss likely to cause serious harm
- **Notification Plan (if Notifiable):**
  - Regulator(s) to notify & target date: [OAIC / IPC NSW / OIC Qld / OVIC — YYYY-MM-DD]
  - Elders / Board briefing date: [YYYY-MM-DD]
  - Individual / community notice method & Sorry Business clearance: [Method & date]
  - Public notification register required (NSW/Qld MNDB)? [Yes / No]
- **Signatories (authorised humans only):**
  - Tenant Incident Lead: ______________________ Date: __________
  - Cultural Safety & Elders Liaison: ___________ Date: __________
  - Legal Counsel (if consulted): _______________ Date: __________
```

## 9. Notification templates by jurisdiction

### 9.1 Platform operator → affected tenant organisation (initial advisory)

```text
Subject: [CONFIDENTIAL — SEV1/SEV2] BlakPath Security/Privacy Incident Advisory — INC-YYYY-NNNN

To: [Tenant Incident Lead & Deputy, Organisation Name]
From: [Platform Incident Lead, Yuma IT / BlakPath]
Date/Time (AEST/AEDT & UTC): [Timestamp]
Severity: [SEV1 / SEV2]

1. Summary
On [date/time], BlakPath detected a [security / privacy / audit integrity] incident
affecting [describe scope in plain language without PII]. We are notifying you
immediately as the custodian of your organisation's records.

2. Current status and containment taken
- [Action 1, e.g. isolated affected component / rotated credentials / blocked source]
- [Action 2, e.g. preserved RDS snapshots, CloudTrail, KMS logs, and audit anchors]
- Encryption & key status: [Confirm whether tenant CMK or plaintext was involved.
  If you hold your own KMS key, you may revoke/disable it immediately to halt all
  reads and jobs.]

3. Records potentially in scope (categories & counts only — no PII attached)
- Record types: [e.g. applications, evidence, correspondence — or "under investigation"]
- Time window: [Start – End]
- Estimated count: [Count or "to be confirmed in next update"]

4. Recommended immediate tenant actions
- Convene your Tenant Incident Lead, Legal Counsel, and Cultural Safety / Elders Liaison.
- Do not communicate directly with community members until scope and Sorry Business
  protocols are checked.
- [Any tenant-side action, e.g. suspend specific user account / review break-glass /
  check customer-held KMS CloudTrail logs]

5. Next update
Our next formal update will be sent by [timestamp] (every [2h / 6h]).
Direct secure contact: [Platform Incident Lead phone / encrypted channel]
```

### 9.2 Commonwealth OAIC — Notifiable Data Breach statement (Privacy Act 1988 s 26WK)

Lodge online at <https://www.oaic.gov.au/privacy/notifiable-data-breaches/report-a-data-breach>.

```text
1. Identity and contact details of the APP entity
   - Legal name: [Organisation legal name]
   - ABN / ICN: [Number]
   - Privacy contact (name, role, phone, email): [Details]
   - Other affected entities (if any — s 26WJ): Yuma IT (software/platform operator,
     assisting with technical containment and forensics)

2. Description of the eligible data breach
   - Date breach occurred: [YYYY-MM-DD]
   - Date organisation became aware: [YYYY-MM-DD]
   - How the breach occurred: [Plain factual description — e.g. unauthorised access,
     compromised credential, misconfiguration — no individual PII]
   - Containment and remediation taken: [Actions taken, including KMS key controls,
     credential revocation, audit chain verification]

3. Kinds of information concerned
   - [e.g. Sensitive information (Aboriginal and Torres Strait Islander Confirmation
     of Aboriginality records, family/genealogy details), contact details, identity
     evidence documents]
   - Approximate number of individuals affected: [Count]

4. Recommended steps for individuals
   - [Clear, practical steps tailored to the affected information — e.g. vigilance
     for impersonation, contacting the organisation's dedicated support line,
     optional IDCARE support if identity documents were involved, and culturally
     safe support via 13YARN]

5. Cultural safety & notification method
   - Confirm how individuals are being notified (direct contact / Elder-mediated /
     plain-English notice, taking Sorry Business protocols into account).
```

### 9.3 NSW IPC — MNDB notification (PPIP Act 1998 Part 6A)

Lodge via the IPC NSW MNDB portal (<https://www.ipc.nsw.gov.au/data-breach-reporting>).

```text
1. Public sector agency details
   - Agency / Council name: [Council / NSW Public Sector Agency name]
   - Head of agency / Privacy Officer contact: [Name, phone, email]
   - Date agency became aware of suspected breach: [YYYY-MM-DD]
   - Date assessment completed (within 30 days under s 59H): [YYYY-MM-DD]

2. Description of the eligible data breach
   - Date breach occurred: [YYYY-MM-DD]
   - Type of breach: [Unauthorised access / Unauthorised disclosure / Loss]
   - How the breach occurred & systems involved: [BlakPath CoA platform operated by
     Yuma IT in ap-southeast-2; concise factual description]
   - Whether breach involves another public sector agency or third party: [Details]

3. Personal information involved
   - Kinds of personal / sensitive information (including Aboriginality / genealogy
     records where applicable): [Categories — no individual PII]
   - Number of individuals affected (known or estimated): [Count]
   - Assessment of serious harm (including cultural & community harm): [Summary]

4. Containment, mitigation, and individual notification
   - Actions taken to contain and mitigate harm: [List]
   - Recommended steps for affected individuals: [List]
   - Method of notifying affected individuals (direct notification / public
     notification register under s 59P if direct notice not reasonably practicable):
     [Details, noting Sorry Business / cultural safety protocols]
   - Internal data breach register reference: [Ref ID]
```

### 9.4 Queensland OIC — MNDB notification (Information Privacy Act 2009 Ch 3A)

Lodge with the Office of the Information Commissioner Queensland (<https://www.oic.qld.gov.au/>).

```text
1. Agency / local government details
   - Agency / Council name: [Organisation legal name]
   - Contact officer (Privacy Officer / CEO delegate): [Name, phone, email]
   - Date agency formed reasonable belief of eligible data breach: [YYYY-MM-DD]

2. Breach description
   - Date(s) of breach and discovery: [YYYY-MM-DD]
   - Summary of how the breach occurred: [Factual description — no PII]
   - Whether personal information was encrypted and whether key was compromised: [Detail]

3. Personal information and harm assessment
   - Categories of personal information affected: [List]
   - Estimated number of individuals affected: [Count]
   - Serious harm assessment (including cultural and community harm): [Summary]

4. Steps taken and notification to individuals
   - Containment and remediation actions completed / in progress: [List]
   - Recommended steps for affected individuals: [List]
   - Individual notification plan (direct notice or public notice on agency website,
     aligned with cultural safety and Sorry Business protocols): [Details]
   - Agency data breach register entry ID: [Ref ID]
```

### 9.5 Victoria OVIC — incident notification (PDP Act 2014 & VPDSF)

Lodge via the OVIC Information Security Incident Notification form (<https://ovic.vic.gov.au/data-protection/information-security-incident-notification/>).

```text
1. Victorian public sector organisation / council details
   - Organisation name: [Council / Agency name]
   - Privacy Officer / Information Security Lead contact: [Name, phone, email]
   - Date incident occurred and date discovered: [YYYY-MM-DD]

2. Incident summary & VPDSF impact
   - Nature of incident: [Confidentiality / Integrity / Availability]
   - Information affected: [Categories of Victorian public sector / community CoA
     records; approximate volume — no individual PII]
   - Information Privacy Principles (IPPs) implicated: [e.g. IPP 4 Data Security,
     IPP 2 Use & Disclosure]
   - Business / community / cultural harm impact rating: [Rating & summary]

3. Containment, recovery, and notification
   - Immediate containment actions taken with platform operator (Yuma IT): [List]
   - Whether affected individuals have been or will be notified (with cultural safety
     and Sorry Business review): [Yes / No / Planned date]
   - Remediation steps to prevent recurrence: [List]
```

### 9.6 Individual / community member notification (plain-English, culturally safe)

> **Before sending:** Confirm with the Cultural Safety & Elders Liaison that the
> affected person or family does not have an active Sorry Business communication
> pause, and confirm whether phone, in-person, or Elder-mediated outreach is more
> appropriate than email or post.

```text
Subject: Important privacy notice from [Organisation Name]

Dear [Name],

We are writing to let you know about a privacy incident at [Organisation Name] that
may have affected some of your information held in our Confirmation of Aboriginality
records system (BlakPath). We are sorry that this happened and want to be open with
you about what occurred, what we have done, and how we can support you.

What happened
On [date], we learned that [plain-English explanation — no jargon]. As soon as we
became aware, we worked with our system provider to stop the issue and secure our
records.

What information was involved
Our records show that the following details linked to your [application / record]
may have been affected:
- [e.g. Your name and contact details]
- [e.g. Family / community information or supporting document uploaded on DATE]
This incident did NOT change any application decision or certificate status.

What we have done
- [Plain-English containment step 1]
- [Plain-English containment step 2]
- We have reported this incident to [OAIC / IPC NSW / OIC Qld / OVIC] and are
  reviewing our safeguards so this does not happen again.

Steps you can take and support available
- Be cautious of unexpected emails, texts, or phone calls asking for personal
  details or identity documents.
- [Any specific practical step — e.g. if an identity document like a driver licence
  or passport was involved, how to contact IDCARE on 1800 595 160 for free support.]
- If this news is distressing or you would like to yarn with someone confidentially,
  free 24/7 culturally safe support is available from 13YARN on 13 92 76.

How to contact us
If you have questions, want to check what information we hold, or prefer to talk in
person with a staff member or Elder liaison, please contact:
- [Name / Role at Organisation]
- Phone: [Number]
- Email: [Email]
- In person: [Office address / hours]

Making a complaint
If you are not satisfied with our response, you can contact [the Office of the
Australian Information Commissioner (OAIC) on 1300 363 992 or oaic.gov.au / your
state privacy regulator: IPC NSW 1800 472 679 | OIC Qld 1800 642 753 | OVIC 1300
006 842].

Warm regards,
[Name and title]
[Organisation Name]
```

## 10. Post-incident review (PIR) template

Conduct a blameless review within **10 business days** of incident closure for all
SEV1 and SEV2 incidents (and selected SEV3 near-misses).

```markdown
# Post-Incident Review — INC-YYYY-NNNN

- **Incident Title:** [Short non-PII description]
- **Severity:** [SEV1 / SEV2 / SEV3]
- **Affected Tenant(s):** [Opaque UUID(s) / count]
- **PIR Facilitator & Participants:** [Names/roles]
- **Date of Review:** [YYYY-MM-DD]

## 1. Timeline & SLA performance

| Milestone                                                 | Timestamp (UTC) | Elapsed from detection | Target met? |
| --------------------------------------------------------- | --------------- | ---------------------- | ----------- |
| Incident began (estimated)                                |                 | —                      | —           |
| Detected                                                  |                 | 0                      | —           |
| Acknowledged & Incident Lead assigned                     |                 |                        |             |
| Initial tenant advisory sent                              |                 |                        |             |
| Contained                                                 |                 |                        |             |
| 30-day NDB assessment completed                           |                 |                        |             |
| Regulator & individual notifications sent (if applicable) |                 |                        |             |
| Fully recovered & verified                                |                 |                        |             |

## 2. Root cause & contributing factors

- **Direct technical/process cause:** [Summary]
- **Contributing factors (detection, prevention, permissions, encryption, runbooks):** [List]
- **What worked well:** [List — e.g. audit hash chain caught divergence, tenant CMK
  fail-closed prevented decryption, Sorry Business check prevented harmful outreach]

## 3. Cultural safety & governance review

- Was the Cultural Safety & Elders Liaison engaged early enough? [Yes / No — notes]
- Were Sorry Business protocols and plain-English communication standards upheld? [Yes / No — notes]
- Did all incident records remain free of applicant PII, genealogy, and secrets? [Yes / No — notes]

## 4. Follow-up actions

| Action ID | Description | Owner | Priority | Due date   | Tracking issue |
| --------- | ----------- | ----- | -------- | ---------- | -------------- |
| ACT-1     |             |       | P0/P1    | YYYY-MM-DD |                |
| ACT-2     |             |       |          |            |                |

## 5. Runbook & control updates

- [ ] `docs/operations-runbook.md` updated (if needed)
- [ ] `docs/incident-response.md` updated (if needed)
- [ ] Automated tests / alerts / IAM guardrails added to prevent recurrence
```

## 11. External contact roster template

Maintain a populated, access-controlled copy of this roster outside the public
repository (and verify quarterly).

| Category / Organisation                          | Contact / Role                                     | Primary phone              | Backup / Portal / Secure email                                                        | Jurisdiction / When to engage                                              |
| ------------------------------------------------ | -------------------------------------------------- | -------------------------- | ------------------------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| **Platform Incident Lead (Yuma IT)**             | [Populate]                                         | [Populate]                 | [Populate]                                                                            | All SEV1–SEV3 platform & security incidents                                |
| **Deputy Platform Incident Lead**                | [Populate]                                         | [Populate]                 | [Populate]                                                                            | Escalation / out-of-hours cover                                            |
| **Tenant Incident Lead (Privacy Officer / CEO)** | [Populate per tenant]                              | [Populate]                 | [Populate]                                                                            | All incidents affecting tenant records                                     |
| **Tenant Cultural Safety & Elders Liaison**      | [Populate per tenant]                              | [Populate]                 | [Populate]                                                                            | All SEV1/SEV2 involving community/CoA/genealogy data                       |
| **Tenant Legal Counsel**                         | [Populate per tenant]                              | [Populate]                 | [Populate]                                                                            | Statutory scheme determination & regulator filings                         |
| **Cyber Insurance Incident Hotline**             | [Populate]                                         | [Populate]                 | [Populate]                                                                            | Notify within policy window on SEV1/SEV2                                   |
| **OAIC (Commonwealth)**                          | Notifiable Data Breaches                           | 1300 363 992               | <https://www.oaic.gov.au/privacy/notifiable-data-breaches/report-a-data-breach>       | Privacy Act 1988 (Cth) Part IIIC eligible breaches                         |
| **IPC NSW**                                      | NSW Privacy Commissioner (MNDB)                    | 1800 472 679               | <https://www.ipc.nsw.gov.au/data-breach-reporting>                                    | NSW councils & NSW public sector agencies (PPIP Act Part 6A)               |
| **OIC Queensland**                               | Qld Information Commissioner (MNDB)                | 1800 642 753               | <https://www.oic.qld.gov.au/>                                                         | Qld councils & Qld public sector agencies (IP Act Ch 3A)                   |
| **OVIC (Victoria)**                              | Victorian Information Commissioner                 | 1300 006 842               | <https://ovic.vic.gov.au/data-protection/information-security-incident-notification/> | Victorian councils & VPS bodies (PDP Act / VPDSF)                          |
| **ACSC (Australian Cyber Security Centre)**      | Cyber Security Hotline                             | 1300 CYBER1 (1300 292 371) | <https://www.cyber.gov.au/report-and-recover/report>                                  | Active cyber attack, ransomware, or significant cyber incident             |
| **13YARN**                                       | Aboriginal & Torres Strait Islander Crisis Support | 13 92 76                   | <https://www.13yarn.org.au/>                                                          | Culturally safe 24/7 support referral for affected community members       |
| **IDCARE**                                       | National Identity & Cyber Support                  | 1800 595 160               | <https://www.idcare.org/>                                                             | Free support when identity documents (licence, passport, etc.) are exposed |
| **AWS Support / TAM (`ap-southeast-2`)**         | Enterprise / Business Support                      | [Populate]                 | AWS Support Console (Account ID: `[Populate]`)                                        | Infrastructure, KMS, CloudTrail, or GuardDuty escalation                   |
| **Cloudflare Support (if enabled)**              | Edge WAF / DDoS Support                            | [Populate]                 | Cloudflare Support Portal                                                             | Active DDoS, WAF bypass, or edge TLS/origin-pull incident                  |

## Related documents

- [`operations-runbook.md`](operations-runbook.md) — operational alert procedures (`audit_integrity_failure`, backups, ClamAV, key outages)
- [`audit-log-design.md`](audit-log-design.md) — tamper-evident hash chains, checkpoints, and S3 Object Lock external anchors
- [`key-lifecycle.md`](key-lifecycle.md) — customer-held key revocation, restore, and crypto-shredding
- [`offboarding.md`](offboarding.md) — AWS Backup retention (35–90 days) and isolated restore deletion replay
- [`subprocessors.md`](subprocessors.md) — public sub-processor register and Australian hosting guarantees
- [`SECURITY.md`](../SECURITY.md) — private vulnerability reporting and safe harbour
