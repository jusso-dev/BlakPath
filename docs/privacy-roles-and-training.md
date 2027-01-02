# Named privacy roles and staff training

> **Foundational invariant:** BlakPath never determines Aboriginality. It does not
> score, rank, predict, infer, auto-approve, or auto-reject identity. Named
> privacy accountability and mandatory cultural-safety training ensure the people
> operating and administering BlakPath uphold community authority, legal privacy
> duties, and trauma-aware care.

This document defines the named privacy and security accountability roles for
**Yuma IT** (platform operator), the tenant privacy contact requirements
collected during organisation onboarding, and the mandatory **privacy** and
**cultural-safety** training programme required before any person is assigned an
operational or privileged role.

> This document is an operational governance standard, not legal advice. Each
> participating Aboriginal Community Controlled Organisation (ACCO), Land
> Council, Prescribed Body Corporate, or local council remains the APP entity or
> public-sector custodian responsible for confirming its statutory obligations
> with its own legal counsel.

## 1. Named platform governance roles (Yuma IT)

Before any production council or community tenant is activated
(`docs/council-onboarding.md`), Yuma IT must maintain named appointments (plus a
named deputy for leave/continuity) for both of the following roles.

### 1.1 Platform Privacy Officer

**Mandate:** Accountable for privacy governance across the BlakPath platform,
alignment with the **Privacy Act 1988 (Cth)** (including the Australian Privacy
Principles and Part IIIC Notifiable Data Breaches) and applicable state/territory
public-sector privacy schemes, and safeguarding Indigenous Data Sovereignty
commitments across all operations in `ap-southeast-2`.

**Core responsibilities:**

- Maintain and review the public in-app Privacy Policy (`/privacy`,
  `frontend/src/pages/public/PrivacyPage.tsx`), [`privacy-architecture.md`](privacy-architecture.md),
  and the public sub-processor register ([`subprocessors.md`](subprocessors.md)),
  ensuring 30-day advance notice for any sub-processor or residency change.
- Lead Privacy Impact Assessments (PIAs) and privacy-by-design reviews before
  shipping new data collections, integrations (such as Entra SSO, SCIM, or
  Outlook Calendar sync), or optional read-only MCP/AI capabilities (which stay
  off by default and may never determine identity).
- Act as the primary platform liaison to Tenant Privacy Officers during privacy
  enquiries, APP 12/13 rights-request technical support, tenant offboarding
  ([`offboarding.md`](offboarding.md)), and SEV1/SEV2 data-breach assessments
  ([`incident-response.md`](incident-response.md)).
- Verify that every platform operator and support engineer completes mandatory
  privacy and cultural-safety training prior to operational role assignment and
  renews it annually (section 4).
- Co-sign the quarterly privileged-access review evidence record
  ([`privileged-access-policy.md`](privileged-access-policy.md)).
- Never contact a tenant's applicants or community members directly unless
  explicitly instructed in writing by the custodian organisation (or compelled
  by law where the custodian cannot act).

### 1.2 Platform Security Owner

**Mandate:** Accountable for information security posture, vulnerability
disclosure intake, cryptographic key governance, privileged access controls, and
independent security assurance for BlakPath.

**Core responsibilities:**

- Own private vulnerability intake and coordinated disclosure under
  [`SECURITY.md`](../SECURITY.md) (acknowledgement within 3 business days,
  initial assessment within 10 business days, mitigation/fix plan within 90 days
  or sooner for critical issues).
- Own the **Privileged Access Governance Policy**
  ([`privileged-access-policy.md`](privileged-access-policy.md)), including JIT
  IAM Identity Center approval rules, 5-business-day break-glass post-use
  reviews, and quarterly access reviews.
- Direct technical containment and forensic evidence preservation for SEV1/SEV2
  security incidents (`audit_integrity_failure`, unauthorised access, KMS/EKS
  compromise) under [`incident-response.md`](incident-response.md).
- Own independent penetration testing, ASD Essential Eight self-assessments,
  and the ISO 27001 / SOC 2 / IRAP assurance roadmap
  ([`security-assurance-roadmap.md`](security-assurance-roadmap.md)).
- Review Security Hub / GuardDuty posture (`infra/aws/README.md`), EKS deploy
  gates (`docs/production-readiness.md`), and annual restore drills
  (`docs/eks-runbook.md`).

### 1.3 Platform appointment register

Update this register whenever a holder or deputy changes (and verify at least
annually). Production go-live requires named individuals to be recorded here and
in the internal on-call directory before tenant activation.

| Role                         | Named appointee (production record)  | Deputy / backup                        | Official contact channel                                                                                                 | Review cadence     |
| ---------------------------- | ------------------------------------ | -------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ | ------------------ |
| **Platform Privacy Officer** | _Appoint & publish prior to go-live_ | _Named deputy required_                | Dedicated privacy inbox published on `/privacy` (e.g. `privacy@blakpath.yumait.au`) and tenant onboarding pack           | Annual / on change |
| **Platform Security Owner**  | _Appoint & publish prior to go-live_ | _Named deputy / CODEOWNERS maintainer_ | GitHub Private Vulnerability Reporting (`SECURITY.md`) and dedicated security inbox (e.g. `security@blakpath.yumait.au`) | Annual / on change |

## 2. Contact publication checklist (Privacy Policy & `SECURITY.md`)

Complete and verify this checklist before initial production go-live, on any
role holder change, and during the annual governance review:

- [ ] **In-app Privacy Policy (`/privacy`):** `frontend/src/pages/public/PrivacyPage.tsx`
      displays current APP 1.4 information, automated-decision transparency
      statement, `ap-southeast-2` residency commitment, OAIC and state regulator
      escalation links (IPC NSW, OIC Queensland, OVIC Victoria), and the
      published Platform Privacy Officer contact details for platform-level
      privacy enquiries (distinct from tenant custodian contacts for applicant
      records).
- [ ] **Public `SECURITY.md`:** [`SECURITY.md`](../SECURITY.md) lists the
      working GitHub Private Vulnerability Reporting URL, references
      `.github/CODEOWNERS` for fallback escalation, states response targets
      (3 / 10 / 90 business days, Canberra time), safe harbour, and supported
      versions, and matches the Platform Security Owner's monitored intake
      channels.
- [ ] **Support & key-custody pages:** `/support` and `/key-custody` reflect the
      same privacy and security escalation channels without conflicting
      addresses.
- [ ] **Inbox routing & monitoring:** Both the Privacy Officer contact inbox and
      Security Owner alert/advisory channels route to **at least two named
      monitored recipients** (primary + deputy) so leave never causes a missed
      acknowledgement or SEV1 notification.
- [ ] **Zero stale personal emails:** Public pages use monitored role-based
      addresses (with named accountability recorded in the register and council
      trust pack) so staff turnover never breaks published links.

## 3. Tenant privacy officer contact collection at onboarding

Each participating council or Aboriginal and Torres Strait Islander organisation
is the legal data custodian (APP entity or public-sector agency) for its CoA
records. BlakPath collects and verifies the tenant's privacy and cultural-safety
escalation contacts **during onboarding, prior to tenant activation**.

### 3.1 Mapping to the onboarding checklist (`docs/council-onboarding.md`)

| Onboarding stage (`docs/council-onboarding.md`)     | Required privacy / governance record                                                                                                                                             | Where recorded                                                                                               |
| --------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| **1. Create tenant (`provision-organisation.cjs`)** | Initial `organisation-admin` email (verified via SES invite + mandatory MFA enrolment)                                                                                           | `organisations`, `membership_invitations`, platform audit chain                                              |
| **1. Readiness checklist: `escalation_contacts`**   | Named **Tenant Privacy Officer / Tenant Incident Lead**, **Deputy Privacy Officer**, **Cultural Safety & Elders Liaison**, and out-of-hours SEV1 contact channel                 | `/settings/organisation` (`organisation_settings.escalationContacts`) + readiness item `escalation_contacts` |
| **1. Readiness checklist: `consent_wording`**       | Organisation-authored APP 5 collection notice and consent wording (naming the organisation's own Privacy Officer contact for applicants)                                         | `/settings/organisation` (`organisation_settings`) + readiness item `consent_wording`                        |
| **1a. Signed agreement (`agreement`)**              | Executed services agreement / data-processing schedule reference confirming custodian/operator breach-notification handoff (4 h SEV1 / 24 h SEV2)                                | `organisation_settings` via `pnpm org:provision -- agreement`                                                |
| **3. Go live (`activate`)**                         | Activation via `pnpm org:provision -- activate` refuses until `escalation_contacts`, `consent_wording`, all other readiness items, validated KMS key, and agreement are recorded | Platform audit chain + tenant onboarding pack                                                                |

### 3.2 Required tenant contact details

Collect and test the following contacts with each onboarding council or ACCO
before opening `publicApplicationsOpen`:

1. **Tenant Privacy Officer / Tenant Incident Lead** (name, title, work email,
   phone) — leads statutory 30-day NDB/MNDB assessment and regulator
   notifications ([`incident-response.md`](incident-response.md)).
2. **Deputy Privacy Officer / Backup Administrator** (name, title, work email,
   phone) — contacted immediately if the primary lead is unreachable during a
   SEV1 (<= 4 h notice) or SEV2 (<= 24 h notice) event.
3. **Cultural Safety & Elders Liaison** (name or designated role/office, contact
   channel) — advises on cultural harm, Sorry Business communication pauses, and
   Elder/community notification protocols.
4. **Records & Legal Counsel contact** (internal council governance officer or
   nominated legal contact) — confirms applicable Commonwealth or state privacy
   statute (NSW PPIP Act Part 6A, Qld IP Act Chapter 3A, Vic PDP Act/VPDSF, or
   equivalent).

**Refresh cadence:** Verify tenant escalation contacts during onboarding,
**annually** (aligned with the organisation's annual review / restore drill),
and immediately whenever the organisation reports a leadership or Privacy
Officer change.

## 4. Mandatory staff privacy and cultural-safety training

### 4.1 Hard gate prior to operational role assignment

**No person may be assigned an operational or privileged role until baseline
privacy and cultural-safety training is completed and recorded.**

This prerequisite applies to:

- All **Yuma IT platform operators**, engineers eligible for JIT AWS/EKS/RDS
  access (`docs/privileged-access-policy.md`), security responders, and support
  personnel.
- All **tenant organisation staff** (intake officers, caseworkers, committee
  secretariat, `audit:view` reviewers, and `organisation-admin` users) prior to
  being granted active tenant memberships in production — verified by the
  organisation's Tenant Privacy Officer / Organisation Administrator at
  onboarding.

### 4.2 Required curriculum

#### Module A — Australian privacy law & BlakPath data protection

1. **Commonwealth Privacy Act 1988 (Cth) & Australian Privacy Principles (APPs):**
   - APP 1 (openness, privacy policy, and automated-decision transparency —
     BlakPath makes zero automated identity decisions).
   - APP 3 & APP 5 (strict rules for **sensitive information**, including racial
     or ethnic origin; valid consent and point-of-collection notices).
   - APP 6 (use and disclosure limitations; purpose binding).
   - APP 8 (cross-border disclosure — strict Australian `ap-southeast-2`
     residency and zero offshore transfer of CoA/genealogy/evidence data).
   - APP 11 (security of personal information, retention, crypto-shredding, and
     35–90 day immutable backup residual periods per [`offboarding.md`](offboarding.md)).
   - APP 12 & APP 13 (handling applicant access and correction rights requests).
   - Part IIIC **Notifiable Data Breaches (NDB)**: recognising a suspected
     eligible breach, immediate internal escalation, and the 30-day assessment
     obligation ([`incident-response.md`](incident-response.md)).
2. **State and territory public-sector privacy laws (for council/government tenants):**
   - **NSW:** Privacy and Personal Information Protection Act 1998 (PPIP Act),
     Information Protection Principles (IPPs), and Part 6A Mandatory
     Notification of Data Breach (MNDB) / IPC NSW.
   - **Queensland:** Information Privacy Act 2009 (IP Act), Queensland Privacy
     Principles, and Chapter 3A MNDB / OIC Queensland.
   - **Victoria:** Privacy and Data Protection Act 2014 (PDP Act), IPPs, and
     Victorian Protective Data Security Framework (VPDSF) / OVIC.
   - **Other jurisdictions (ACT, WA, SA, Tas, NT):** Recognising that local
     councils and public bodies follow state/territory statutory regimes rather
     than the Commonwealth Privacy Act.
3. **BlakPath operational privacy rules:**
   - Never copy applicant names, genealogy, evidence, bearer links, or secrets
     into tickets, logs, email, chat, or screenshots.
   - Never bypass ClamAV quarantine, edit `audit_events`, or run ad-hoc SQL
     writes against production.
   - Respect customer-held KMS key revocation (fail-closed means stop; never
     seek workarounds).

#### Module B — Cultural safety, Indigenous Data Sovereignty & trauma-aware care

1. **Community authority and the foundational invariant:** Understanding the
   significance of Confirmation of Aboriginality (CoA), why identity
   determination belongs exclusively to authorised Aboriginal and Torres Strait
   Islander communities, and why software must never score, rank, predict,
   infer, approve, or reject Aboriginality.
2. **Indigenous Data Sovereignty & CARE Principles:** Collective Benefit,
   Authority to Control, Responsibility, and Ethics — how tenant isolation,
   Australian data residency, customer-held encryption keys, and public
   open-source code support community governance.
3. **Trauma-informed record handling:** Recognising the historical context of
   Stolen Generations, displacement, and institutional record-keeping trauma;
   handling genealogy, family-link narratives, and identity evidence with
   dignity, plain respectful Australian English, and strict confidentiality.
4. **Sorry Business & cultural harm:** Respecting Sorry Business communication
   pauses in case correspondence, avoiding culturally unsafe contact, and
   recognising cultural, relational, and community harms during security or
   privacy incidents ([`incident-response.md`](incident-response.md#5-cultural-harm-elder--community-notification-protocol)).
5. **Accredited / community-endorsed delivery:** Platform operators complete
   cultural-safety training delivered or endorsed by a recognised Aboriginal and
   Torres Strait Islander training provider (for example, an Indigenous-led
   registered training organisation or community-endorsed cultural competency
   programme). Participating councils and ACCOs apply their own local cultural
   induction and Elder-guided protocols for their staff.

### 4.3 Refresher cadence and triggers

- **Annual refresher:** Every operational staff member must complete both the
  Privacy refresher (Module A) and Cultural Safety refresher (Module B) within
  **12 months** of their previous completion date. Access eligibility is checked
  during each quarterly access review (`docs/privileged-access-policy.md`);
  overdue staff (> 30 days past due date) have JIT privileged access suspended
  until refreshed.
- **Event-driven refresher (within 30 calendar days):** Triggered by a material
  legislative change (Commonwealth or state privacy reforms), a SEV1/SEV2
  privacy or cultural-harm incident lesson learned, or promotion into a
  privileged operator / `organisation-admin` / `audit:view` role.

## 5. Training completion record template

Maintain this register in the restricted governance archive (platform register
maintained by the Platform Privacy Officer; tenant register maintained by each
organisation's Tenant Privacy Officer). **Do not include applicant personal
information or sensitive case details in training records.** Retain completed
records for at least **7 years** to evidence APP 1.2 ("reasonable steps") and
ISO 27001 / SOC 2 compliance.

```markdown
# Privacy & Cultural-Safety Training Completion Register — YYYY

- **Organisation:** Yuma IT (Platform Operator) / <Tenant Legal Name>
- **Custodian / Privacy Officer:** <Name, Role>
- **Last audited:** YYYY-MM-DD

| Staff ID / Name | Operational Role | Module A: Privacy (APP + State Laws) Date | Module A Provider / Evidence Ref | Module B: Cultural Safety Date | Module B Provider (Indigenous-led / Endorsed) | Next Annual Refresher Due | Verified By (Privacy Officer) | Role Access Approved (Y/N) |
| --------------- | ---------------- | ----------------------------------------- | -------------------------------- | ------------------------------ | --------------------------------------------- | ------------------------- | ----------------------------- | -------------------------- |
|                 |                  | YYYY-MM-DD                                |                                  | YYYY-MM-DD                     |                                               | YYYY-MM-DD                |                               |                            |

## Annual attestation

I confirm that all active staff holding operational, administrative, or
privileged roles in the register above completed mandatory privacy (Australian
Privacy Principles and applicable state public-sector privacy laws) and
cultural-safety training prior to role assignment and remain within the
12-month refresher window.

- **Privacy Officer signature:** _______________________ Date: YYYY-MM-DD
```

## Related documents

- [`council-onboarding.md`](council-onboarding.md) — tenant onboarding workflow and readiness checklist (`escalation_contacts`, `consent_wording`)
- [`incident-response.md`](incident-response.md) — Commonwealth NDB, state MNDB, and cultural harm / Elder notification protocol
- [`privileged-access-policy.md`](privileged-access-policy.md) — zero standing access, JIT elevation, and quarterly access-review SOP
- [`privacy-architecture.md`](privacy-architecture.md) — technical data minimisation, encryption inventory, and AI boundaries
- [`subprocessors.md`](subprocessors.md) — public sub-processor register and Australian residency commitments
- [`SECURITY.md`](../SECURITY.md) — private vulnerability reporting, response targets, and safe harbour
