# Independent security assurance roadmap

> **Foundational invariant:** BlakPath never determines Aboriginality. It does not
> score, rank, predict, infer, auto-approve, or auto-reject identity. Independent
> penetration testing, Essential Eight assessments, and security certifications
> validate technical isolation, cryptographic custody, and governance controls —
> never automated identity judgements.

This document defines BlakPath's independent security assurance programme for
**Yuma IT** and participating councils / Aboriginal and Torres Strait Islander
organisations:

1. **Independent penetration test scope**, remediation SLAs, retest rules, and
   council attestation workflow;
2. **ASD Essential Eight Maturity Model** self-assessment matrix (current state
   versus Maturity Level 2/3 targets and verifiable evidence paths); and
3. **Certification and government assurance roadmap** (ISO/IEC 27001:2022,
   SOC 2 Type II, and IRAP applicability criteria).

> **Honest posture statement:** BlakPath is public open-source software
> (`AGPL-3.0-only`, "Public code. Open for audit."). Yuma IT does **not** claim
> ISO/IEC 27001, SOC 2 Type II, or IRAP certification until an accredited
> independent assessor issues a formal certificate or report. AWS `ap-southeast-2`
> infrastructure inheritance is distinguished clearly from BlakPath application
> and operator controls below.

---

## 1. Independent penetration test scope and workflow

### 1.1 Engagement cadence and methodology

- **Tester qualification:** Independent Australian penetration testing firm with
  **CREST** (or CHECK-equivalent) accredited testers specialising in web
  applications, Go/SPA APIs, OIDC/WebAuthn identity, AWS KMS cryptography, and
  Amazon EKS security.
- **Cadence:**
  1. **Pre-production go-live test** prior to onboarding the first production
     council or community tenant (`docs/production-readiness.md`).
  2. **Annual full-scope re-engagement** thereafter.
  3. **Targeted delta test** prior to releasing major changes to authentication,
     cryptography/KMS custody, tenant isolation, or external integrations.
- **Test model:** **Grey-box / white-box** testing against a production-equivalent
  staging deployment in `ap-southeast-2` (`blakpath-staging` EKS namespace) with
  full access to this public repository, OpenAPI/route definitions, and seeded
  **synthetic multi-tenant accounts** covering all 11 system roles.
- **Strict data safety rules:** Never test against real applicant, genealogy, or
  council production records. Synthetic fixtures only. Follow [`SECURITY.md`](../SECURITY.md)
  safe-harbour boundaries if any unintended exposure is encountered.

### 1.2 Mandatory in-scope attack surfaces

Every annual and pre-go-live penetration test must explicitly cover all seven
domains below:

| #   | Scope domain                                                    | Components & target paths                                                                                                                                                                                                  | Key test objectives                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| --- | --------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| 1   | **Go HTTP/SPA server & Asynq worker**                           | `backend/cmd/server`, `backend/cmd/worker`, `backend/internal/domains/*`, `backend/internal/middleware/*`, `backend/internal/db/*`, `backend/internal/audit/*`, `backend/internal/pdf/*`                                   | Cross-tenant IDOR / `TenantScope` bypass across all 11 system roles & 50 permissions; separation-of-duties bypass; SQL injection across `pgx/v5` (`SimpleProtocol`); CSRF / `Origin` + `application/json` mutation guard bypass; `__Host-` session cookie fixation/hijacking; Redis rate-limit bypass & `clientIp` spoofing (`CF-Connecting-IP` + `ORIGIN_VERIFY_SECRET`); `rowVersion` race conditions; PDF injection (`gopdf`); audit-log tampering, forgery, or PII leakage                                                                                                                                                                                                                   |
| 2   | **Vite React 19 SPA & strict nonce CSP**                        | `frontend/src/*`, Go SPA nonce injector (`backend/cmd/server`), Zod v4 (`jitless: true`), public portal, `/verify` certificate verification page                                                                           | Stored/reflected/DOM XSS; CSP nonce reuse, predictability, or script-gadget bypass; clickjacking / MIME sniffing / `Cache-Control: no-store` header verification; open redirects; client-side prototype pollution; applicant-link / certificate `/verify` enumeration and salted holder-name timing/oracle resistance                                                                                                                                                                                                                                                                                                                                                                            |
| 3   | **Authentication, passkeys, TOTP, Entra ID SSO & SCIM 2.0**     | `backend/internal/auth/*`, `/api/auth/*`, `/api/sso/*`, `/api/scim/v2/{orgId}/*`                                                                                                                                           | Argon2id password spraying / lockout controls; WebAuthn passkey challenge replay, RP-ID/origin binding, and attestation checks; TOTP & recovery-code brute-force/replay; bypassing mandatory staff MFA gate or step-up re-authentication; Entra ID OIDC SSO (DNS TXT domain verification `_blakpath-verify.<domain>`, tenant issuer pinning, `amr` MFA claim enforcement, UPN linking vs `mail`, OAuth state/nonce CSRF); SCIM bearer-token brute force, cross-org path traversal, and `allowOrganisationAdmin` privilege escalation                                                                                                                                                             |
| 4   | **Per-tenant KMS BYOK/XKS key custody & cryptography**          | `backend/internal/crypto/*`, `backend/internal/tenantcrypto/*`, `/settings/encryption-keys`, `/api/organisation-keys`, CoA KMS signing, optional escrow vault (`docs/customer-held-keys.md`, `docs/key-escrow-runbook.md`) | AES-256-GCM envelope v2 (`blakpath-aad-v2`) ciphertext swapping across rows, columns, tables, or organisations; key-enrolment handshake & wrong-context refusal bypass; key health-check abuse; fail-closed verification (`TENANT_KEY_UNAVAILABLE` HTTP 423/503 within 5-minute cache TTL) upon CMK disable/revoke; CoA certificate signature forgery / canonicalisation bugs; escrow ceremony & dual-control vault isolation review                                                                                                                                                                                                                                                             |
| 5   | **Bilateral Outlook Microsoft Graph sync & webhook boundaries** | `backend/internal/domains/outlook/*`, `/api/calendar/outlook/*`, `backend/internal/domains/integrations/*`, `/api/webhooks/*` (`docs/outlook-calendar-sync.md`)                                                            | OAuth 2.0 + PKCE (`S256`) code-interception / state replay; KMS-sealed token & `deltaLink` protection; SSRF & DNS-rebinding against `integrations.SafeDialContext`, redirect blocking (`http.ErrUseLastResponse`), and strict host allowlists (`login.microsoftonline.com`, `graph.microsoft.com`) on `@odata.nextLink` and `deltaLink`; unauthenticated webhook (`POST /api/calendar/outlook/webhook`) spoofing, `validationToken` reflection XSS/injection, and constant-time `SHA-256(clientState)` bypass; confidential meeting data leakage (`minutes`, `notes`, `quorum_note`, packs must never leave BlakPath); tenant outbound webhook SSRF into VPC/IMDS/in-cluster services            |
| 6   | **S3 quarantine & ClamAV malware-scanning pipeline**            | `backend/internal/storage/*`, Asynq `malware-scan` queue, `blakpath-clamav`, `blakpath-clamav-mirror` (`docs/evidence-scanning-design.md`)                                                                                 | Presigned upload tampering (size limits, content-type mismatch, prefix traversal); accessing or promoting quarantined/infected objects prior to scan completion; EICAR, polyglot files, archive/zip bombs, malformed PDFs, and ClamAV DoS; fail-closed verification when ClamAV is offline or signatures expire; cross-tenant presigned download URL guessing or replay; verifying `blakpath-web` cannot read quarantine or delete evidence                                                                                                                                                                                                                                                      |
| 7   | **EKS / AWS network & Pod Identity isolation**                  | `infra/aws/*`, `infra/k8s/*`, Cloudflare mTLS / AWS WAFv2 / ALB edge (`docs/eks-runbook.md`, `docs/adr/0001-dedicated-cluster.md`)                                                                                         | Private EKS API exposure check; cross-namespace pod-to-pod access blocked by EKS Auto Mode `NetworkPolicy` (`infra/k8s/base/network-policy.yaml`) and narrowed RFC1918 egress; container escape / Pod Security `restricted` enforcement; EKS Pod Identity privilege escalation (`blakpath-web` vs `blakpath-worker`; zero AWS credentials on `blakpath-clamav` and `blakpath-migrate`); External Secrets Operator cross-namespace secret-sync denial (`infra/aws/eks-boundary.example.yaml`); direct ALB origin bypass around Cloudflare mTLS + `ORIGIN_VERIFY_SECRET`; `/api/health` blocked at public edge; RDS Proxy TLS `verify-full` & S3 Object Lock (`S3_BUCKET_AUDIT_ANCHORS`) integrity |

### 1.3 Remediation SLAs, independent retest, and council attestation workflow

1. **Triage & severity rating:** Findings are rated using CVSS v3.1 adjusted for
   BlakPath business/cultural impact (any cross-tenant isolation break,
   authentication/MFA bypass, audit-chain tamper, or customer-key bypass is
   automatically **Critical** regardless of base score).
2. **Remediation SLAs:**

   | Finding severity | Target fix SLA   | Release / go-live gate                                         | Independent retest required                                    |
   | ---------------- | ---------------- | -------------------------------------------------------------- | -------------------------------------------------------------- |
   | **Critical**     | 7 calendar days  | **Hard block** on production go-live / tenant onboarding       | Yes (mandatory)                                                |
   | **High**         | 14 calendar days | **Hard block** on production go-live / tenant onboarding       | Yes (mandatory)                                                |
   | **Medium**       | 45 calendar days | Documented remediation plan required prior to go-live          | Yes for auth/crypto/isolation; internal verification otherwise |
   | **Low / Info**   | 90 calendar days | Tracked in backlog or formally risk-accepted by Security Owner | No (verified at next annual test)                              |

3. **Independent retest:** After fixes land on `main` (with regression unit/E2E
   tests where applicable) and deploy to staging, the penetration testing firm
   independently retests all Critical, High, and scoped Medium findings and
   updates finding statuses to `Closed / Verified`.
4. **Council attestation letter workflow:**
   - The testing firm issues a **sanitised Letter of Attestation & Executive
     Summary** containing: engagement dates, tested commit/release digest,
     summary of all 7 in-scope domains, methodology, aggregate finding counts by
     severity, and independent retest closure status — with **zero** exploit
     payloads, credentials, or tenant data.
   - The **Platform Security Owner** reviews the Letter of Attestation and files
     both the full report (restricted internal archive) and the sanitised Letter
     of Attestation (council assurance pack).
   - Prospective and active councils, ACCOs, and their appointed auditors
     receive the current **Letter of Attestation** (and redacted executive
     summary under NDA where requested) as part of onboarding and annual
     assurance packs.

---

## 2. ASD Essential Eight Maturity Model self-assessment

Self-assessment against the **Australian Signals Directorate (ASD) Essential
Eight Maturity Model (November 2023 revision)**.

- **Initial production target (councils / ACCOs):** **Maturity Level 2 (ML2)**
  across all applicable strategies.
- **High-assurance / government target:** **Maturity Level 3 (ML3)** where
  required by state public-sector frameworks (e.g. NSW Cyber Security Policy,
  Victorian VPDSF) or Commonwealth agency sponsorship.

> Self-assessment is tracked internally by the Platform Security Owner and
> re-validated **semi-annually** and alongside each annual penetration test. It
> is **not** an independent Essential Eight audit until assessed by an external
> IRAP/CREST assessor.

| #   | Essential Eight Strategy                      | Scope / Applicability                                                                            | Current Implemented State                                                                                                                                                                                                                                                                                                                                                                                               | Current Assessed Level                     | Target Level              | Key Gaps & Actions to Reach Target                                                                                                                                                                                                                                 | Evidence Paths                                                                                                                                                                                                    |
| --- | --------------------------------------------- | ------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------ | ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | **Application control**                       | Production EKS containers (`ap-southeast-2`) & operator workstations                             | Production workloads run minimal multi-stage Go/distroless-style images pinned by immutable `@sha256` digests (`scripts/eks-deploy.sh`), non-root, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, all Linux capabilities dropped (`Pod Security: restricted`). Operator macOS/endpoint application allowlisting is managed outside the repo.                                                        | **ML2 (Platform) / ML1 (Endpoints)**       | **ML2** (roadmap **ML3**) | Enforce MDM-backed application control (signed/allowlisted binaries + execution logging) on all Yuma IT operator workstations; enforce container image signature verification (Cosign/Sigstore admission policy) in EKS for ML3.                                   | [`Dockerfile`](../Dockerfile), [`scripts/eks-deploy.sh`](../scripts/eks-deploy.sh), [`infra/k8s/base/`](../infra/k8s/base/), [`docs/eks-runbook.md`](eks-runbook.md)                                              |
| 2   | **Patch applications**                        | Go backend, Vite SPA, container base images, ClamAV, EKS add-ons, & operator endpoints           | Grouped automated dependency updates via Dependabot (`npm`, `docker`, `github-actions`, Go modules), CI Trivy vulnerability scanning + SBOM generation + Gitleaks (`.github/workflows/`), private ClamAV signature mirror alerting if signatures > 48 h (`clamav_signature_age`), and immutable digest rollouts.                                                                                                        | **ML2 (Platform CI) / ML1 (SLA tracking)** | **ML2** (roadmap **ML3**) | Formalise 48-hour emergency patch SLA for internet-facing critical/exploited CVEs (KEV) and 2-week standard SLA across both EKS images and operator laptops; retain automated vulnerability-scan closure logs per quarter.                                         | [`.github/dependabot.yml`](../.github/dependabot.yml), [`.github/workflows/`](../.github/workflows/), [`docs/operations-runbook.md`](operations-runbook.md)                                                       |
| 3   | **Configure Microsoft Office macro settings** | Operator corporate endpoints (not applicable to Linux EKS servers; uploaded docs never executed) | BlakPath servers run Linux Go binaries and **never execute Microsoft Office or macros**; uploaded `.docx`/`.xlsx`/evidence files stay quarantined until ClamAV (`zINSTREAM`) scans them and are served via presigned downloads only. Corporate Office macro policy sits on operator endpoints.                                                                                                                          | **N/A (Servers) / ML1 (Endpoints)**        | **ML2** (roadmap **ML3**) | Document and verify MDM/Intune policy blocking internet-sourced macros and restricting macros to signed/trusted locations (or disabling Office macros entirely) on all Yuma IT operator devices.                                                                   | [`docs/evidence-scanning-design.md`](evidence-scanning-design.md), [`docs/threat-model.md`](threat-model.md)                                                                                                      |
| 4   | **User application hardening**                | BlakPath web SPA / HTTP headers & operator browsers/PDF readers                                  | Strict per-request nonce CSP (`backend/internal/middleware`), Zod v4 `jitless: true`, no inline eval, `Cache-Control: no-store` on sensitive routes, Cloudflare WAF + AWS WAFv2, strict security headers, and CSV formula-injection neutralisation on audit exports. Operator browser hardening is managed via MDM.                                                                                                     | **ML2 (App edge) / ML1 (Endpoints)**       | **ML2** (roadmap **ML3**) | Enforce managed browser policies on Yuma IT operator endpoints (block Flash/Java/untrusted extensions, enforce DNS-over-HTTPS / safe browsing, disable untrusted PDF JS) and capture quarterly MDM compliance exports.                                             | [`backend/internal/middleware/`](../backend/internal/middleware/), [`docs/production-readiness.md`](production-readiness.md), [`docs/audit-monthly-review.md`](audit-monthly-review.md)                           |
| 5   | **Restrict administrative privileges**        | AWS account, EKS cluster, RDS PostgreSQL, GitHub repo, & BlakPath `organisation-admin`           | Zero standing admin access to production data; JIT AWS/EKS/RDS via IAM Identity Center; Pod Identity least privilege (`blakpath-web`, `blakpath-worker`, none on ClamAV/migrate); ban on ad-hoc SQL writes (audited CLI Jobs only); `audit_events` append-only; branch protection + `CODEOWNERS`; quarterly access-review SOP.                                                                                          | **ML2 (Policy & IAM design)**              | **ML2** (roadmap **ML3**) | Complete first full quarterly access-review cycle with IAM Access Analyzer unused-access sign-off (`infra/aws/unused-access-review.md`) and verify automated JIT approval/expiry logging in CloudTrail; add privileged access workstation (PAW) hardening for ML3. | [`docs/privileged-access-policy.md`](privileged-access-policy.md), [`infra/aws/unused-access-review.md`](../infra/aws/unused-access-review.md), [`docs/branch-protection.md`](branch-protection.md)               |
| 6   | **Patch operating systems**                   | EKS Auto Mode managed nodes, RDS PostgreSQL 16, ElastiCache Redis, & operator workstations       | Managed AWS data plane (RDS PostgreSQL, ElastiCache) and EKS Auto Mode managed nodes handle underlying host OS patching in `ap-southeast-2`; GuardDuty and Security Hub (FSBP v1.0.0 & CIS v5.0.0) monitor account posture (`infra/aws/account-guardrails.example.yaml`).                                                                                                                                               | **ML2 (AWS Managed) / ML1 (Endpoints)**    | **ML2** (roadmap **ML3**) | Document RDS/EKS maintenance-window patching cadence (<= 48 h for critical exploited OS CVEs, <= 2 weeks routine) and verify MDM OS-patch compliance across 100% of operator laptops.                                                                              | [`infra/aws/account-guardrails.example.yaml`](../infra/aws/account-guardrails.example.yaml), [`docs/production-readiness.md`](production-readiness.md), [`docs/eks-runbook.md`](eks-runbook.md)                   |
| 7   | **Multi-factor authentication**               | BlakPath staff/admins, Entra SSO, AWS IAM Identity Center, GitHub, & Cloudflare                  | Mandatory staff MFA (WebAuthn phishing-resistant passkeys or verified TOTP) enforced before any tenant tools open; step-up re-auth for sensitive actions; Entra ID SSO rejects logins unless ID token `amr` includes a second factor; phishing-resistant MFA required for AWS IAM Identity Center and GitHub maintainers.                                                                                               | **ML2 (App & Platform)**                   | **ML2** (roadmap **ML3**) | Enforce phishing-resistant WebAuthn/FIDO2-only (disallowing TOTP fallback) for all platform operators (`platform-operator`, AWS IAM Identity Center, GitHub `CODEOWNERS`) and offer tenant-level "passkeys only" policy option to reach ML3.                       | [`docs/authentication.md`](authentication.md), [`docs/privileged-access-policy.md`](privileged-access-policy.md), [`docs/council-onboarding.md`](council-onboarding.md)                                           |
| 8   | **Regular backups**                           | RDS PostgreSQL, S3 evidence & quarantine buckets, audit anchors                                  | AWS Backup (`infra/aws/backup-plan.example.yaml`) in `ap-southeast-2` with CMK encryption, **compliance-mode Vault Lock (35–90 days)** preventing deletion/shortening even by privileged roles, continuous PITR + daily snapshots, `blakpath-backup-job-failed` alerting, S3 Object Lock on `S3_BUCKET_AUDIT_ANCHORS`, and documented isolated restore drills (`scripts/verify-restore-drill.sh`, `pnpm test:restore`). | **ML3 (Platform data tier)**               | **ML2 / ML3**             | Execute and archive scheduled quarterly isolated production restore drills (measuring RTO/RPO, verifying audit-chain integrity and tenant key re-grant) and confirm off-account immutable backup monitoring.                                                       | [`infra/aws/backup-plan.example.yaml`](../infra/aws/backup-plan.example.yaml), [`docs/production-readiness.md`](production-readiness.md), [`scripts/verify-restore-drill.sh`](../scripts/verify-restore-drill.sh) |

---

## 3. Certification and government assurance roadmap

### 3.1 ISO/IEC 27001:2022 roadmap

**Target scope:** Design, development, operation, and support of the BlakPath
Confirmation of Aboriginality platform hosted in AWS `ap-southeast-2` (Sydney),
operated by Yuma IT.

| Phase | Milestone                                          | Target window        | Key deliverables & exit criteria                                                                                                                                                                                                                                                                                         |
| ----- | -------------------------------------------------- | -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| **1** | **ISMS foundation & gap assessment**               | Pre-launch – Month 3 | Define ISMS scope, risk assessment methodology, asset/risk register, and Annex A **Statement of Applicability (SoA)** aligned with ISO/IEC 27001:2022; leverage baseline governance docs (`privileged-access-policy.md`, `privacy-roles-and-training.md`, `incident-response.md`, `subprocessors.md`, `offboarding.md`). |
| **2** | **Control operation & evidence collection**        | Months 3 – 9         | Complete at least **2 quarterly access reviews**, **1 full penetration test + retest**, **2 isolated restore drills**, **100% staff privacy & cultural-safety training**, and **1 NDB/cultural-harm tabletop exercise**.                                                                                                 |
| **3** | **Internal ISMS audit & Management Review**        | Months 9 – 11        | Independent internal audit against ISO/IEC 27001:2022 clauses 4–10 and Annex A; close major non-conformities; formal Management Review minutes signed by leadership.                                                                                                                                                     |
| **4** | **Stage 1 & Stage 2 external certification audit** | Months 12 – 15       | Accredited **JAS-ANZ** Certification Body (CAB) conducts Stage 1 (documentation readiness) and Stage 2 (operational effectiveness) audits; certificate published to council assurance pack; annual surveillance audits thereafter.                                                                                       |

### 3.2 SOC 2 Type II roadmap

**Target Trust Services Criteria:** **Security** (Common Criteria),
**Availability**, **Confidentiality**, and **Privacy** (aligned with
Australian Privacy Principles and council procurement questionnaires).

| Phase | Milestone                                      | Target window | Key deliverables & exit criteria                                                                                                                                         |
| ----- | ---------------------------------------------- | ------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| **1** | **Readiness assessment & control mapping**     | Months 3 – 6  | Map BlakPath controls once across ISO 27001 Annex A and AICPA Trust Services Criteria (shared evidence library to avoid duplicate operational overhead).                 |
| **2** | **SOC 2 Type I examination (point-in-time)**   | Months 6 – 9  | Independent CPA firm attests to control design at a fixed date; usable as interim assurance for early council tenders.                                                   |
| **3** | **SOC 2 Type II observation period (6–12 mo)** | Months 9 – 18 | Continuous automated evidence capture from CloudTrail, Security Hub, AWS Backup, GitHub branch protection/PR approvals, CI security scans, and quarterly access reviews. |
| **4** | **SOC 2 Type II report issuance & renewal**    | Month 18+     | Independent SOC 2 Type II report issued under NDA to participating councils and ACCOs; renewed annually on a rolling 12-month observation window.                        |

### 3.3 IRAP applicability criteria (Australian Government ISM)

The **Information Security Registered Assessors Program (IRAP)** assesses
systems against the **Australian Government Information Security Manual (ISM)**
and **Protective Security Policy Framework (PSPF)**.

1. **Infrastructure inheritance (`ap-southeast-2`):** Underlying AWS Sydney
   services used by BlakPath (RDS, ElastiCache, S3, KMS, EKS, SES, Secrets
   Manager, CloudTrail, AWS Backup, GuardDuty, Security Hub) are independently
   **IRAP-assessed up to PROTECTED** (`docs/subprocessors.md`). Infrastructure
   inheritance does **not** automatically make BlakPath itself IRAP-assessed;
   Yuma IT remains responsible for application, EKS configuration, KMS key
   policies, and organisational controls.
2. **When BlakPath does NOT require a formal IRAP assessment:**
   - Standard **local council** and **Aboriginal Community Controlled
     Organisation (ACCO)** deployments handling **OFFICIAL: Sensitive** personal
     and CoA records are typically governed by the Privacy Act 1988 (Cth) or
     state public-sector privacy/cyber frameworks (NSW Cyber Security Policy,
     Qld IS18, Vic VPDSF). For these customers, **public open-source auditability
     - independent annual CREST penetration test + Essential Eight ML2 +
       ISO 27001 / SOC 2 Type II + customer-held KMS keys** satisfy procurement
       assurance without formal IRAP sponsorship.
3. **Criteria triggering a BlakPath-level IRAP assessment:**
   - Onboarding a **Commonwealth Government agency** (or statutory body subject
     to the PSPF) that requires an IRAP assessment prior to issuing an Authority
     to Operate (ATO);
   - Processing or storing records formally classified at **PROTECTED**; or
   - A state government department procurement contract that explicitly mandates
     an IRAP Cloud Security Assessment Report.
4. **Architectural readiness for IRAP (if triggered):**
   - BlakPath's architecture is already aligned to ISM **OFFICIAL: Sensitive**
     controls and prepared for a sponsored **PROTECTED** IRAP assessment via:
     dedicated isolated EKS cluster (`docs/adr/0001-dedicated-cluster.md`),
     100% Australian `ap-southeast-2` hosting with zero offshore transfer,
     customer-held FIPS 140-3 Level 3 KMS CMKs / XKS, immutable CloudTrail and
     S3 Object Lock audit anchors, mandatory phishing-resistant MFA, and
     Essential Eight ML2→ML3 progression.
   - Where a government customer triggers IRAP, Yuma IT engages an
     **ASD-endorsed IRAP assessor** to produce a System Security Plan (SSP),
     Security Risk Management Plan (SRMP), and IRAP Assessment Report covering
     the exact deployment boundary.

## Related documents

- [`threat-model.md`](threat-model.md) — assets, trust boundaries, STRIDE analysis, and fail-secure guarantees
- [`production-readiness.md`](production-readiness.md) — release gate, monitoring signals, and restore drills
- [`privileged-access-policy.md`](privileged-access-policy.md) — zero standing access, JIT elevation, and quarterly access reviews
- [`privacy-roles-and-training.md`](privacy-roles-and-training.md) — named Privacy Officer / Security Owner and staff training
- [`customer-held-keys.md`](customer-held-keys.md) — client key custody, revocation, and auditor walkthrough
- [`outlook-calendar-sync.md`](outlook-calendar-sync.md) — bilateral Outlook Graph sync SSRF, webhook, and confidentiality invariants
- [`evidence-scanning-design.md`](evidence-scanning-design.md) — S3 quarantine and in-cluster ClamAV scanning pipeline
- [`incident-response.md`](incident-response.md) — NDB / MNDB and cultural-harm incident response plan
- [`SECURITY.md`](../SECURITY.md) — private vulnerability reporting, response targets, and safe harbour
