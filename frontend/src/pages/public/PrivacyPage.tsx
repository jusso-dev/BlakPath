import { useEffect } from 'react';
import Link from 'next/link';

export function PrivacyPage() {
  useEffect(() => {
    document.title = 'Privacy · BlakPath';
  }, []);

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
    >
      <h1 className="text-3xl font-semibold tracking-tight">Privacy</h1>
      <p className="text-muted-foreground mt-3 text-sm">
        Last reviewed: December 2026 · Plain-English summary under the Australian Privacy
        Principles (APP 1.4).
      </p>

      <div className="text-muted-foreground mt-8 space-y-8 leading-7">
        <section aria-labelledby="privacy-role" className="space-y-3">
          <h2 id="privacy-role" className="text-foreground text-xl font-semibold">
            Role of BlakPath and community control
          </h2>
          <p>
            BlakPath is record-keeping and case-management software operated for
            authorised Aboriginal and Torres Strait Islander organisations administering
            Confirmation of Aboriginality applications. Each organisation controls its own
            records and remains the custodian and APP entity responsible for how it
            collects, uses, retains, and discloses community information.
          </p>
        </section>

        <section aria-labelledby="privacy-automated-decisions" className="space-y-3">
          <h2
            id="privacy-automated-decisions"
            className="text-foreground text-xl font-semibold"
          >
            No automated decision-making
          </h2>
          <p>
            BlakPath makes <strong>no automated decisions</strong> &mdash; identity
            authority rests exclusively with authorised humans (Privacy Act 1988
            automated-decision transparency statement, December 2026). BlakPath never uses
            software, artificial intelligence, algorithms, or scoring to evaluate, rank,
            predict, infer, approve, or reject a person&rsquo;s Aboriginality.
          </p>
          <p>
            Every review, committee vote, confirmation outcome, and signed certificate is
            a recorded act by authorised people within the relevant organisation. Optional
            external read-only tool integrations remain disabled by default, require
            explicit organisation governance approval to turn on, and cannot alter or
            decide any case.
          </p>
        </section>

        <section aria-labelledby="privacy-information" className="space-y-3">
          <h2 id="privacy-information" className="text-foreground text-xl font-semibold">
            Kinds of information handled and how it is used
          </h2>
          <p>
            Information is collected directly from applicants, authorised representatives,
            or organisation staff through tenant-configured intake forms and casework
            screens, and is held solely for administering Confirmation of Aboriginality
            applications, committee determinations, certificate issuance and verification,
            correspondence, consent and privacy-rights tracking, and statutory
            record-keeping.
          </p>
          <ul className="list-disc space-y-2 pl-5">
            <li>
              <strong className="text-foreground">
                Application and sensitive records:
              </strong>{' '}
              names, contact details, community and family connections, supporting
              documents, correspondence, committee records, consent records, and
              certificates held for an organisation&rsquo;s confirmation process.
            </li>
            <li>
              <strong className="text-foreground">Staff and account details:</strong>{' '}
              organisation memberships, roles, multi-factor authentication metadata, and
              session records.
            </li>
            <li>
              <strong className="text-foreground">Tamper-evident audit logs:</strong> who
              viewed or changed a record and when, kept without copying personal file
              contents or sensitive notes into audit metadata.
            </li>
          </ul>
        </section>

        <section aria-labelledby="privacy-protection" className="space-y-3">
          <h2 id="privacy-protection" className="text-foreground text-xl font-semibold">
            Collection notices, encryption, storage location, and sub-processors
          </h2>
          <p>
            Organisations publish their own APP 5 point-of-collection notice and consent
            wording, which is shown for acknowledgement on public form links before
            submission and snapshotted with each recorded consent. Uploaded evidence is
            held in quarantine until it passes in-cluster malware scanning (self-hosted
            ClamAV) and is never released while unscanned.
          </p>
          <p>
            Application data, genealogy records, evidence, and compliance-locked backups
            are stored exclusively in Australia (Sydney, <code>ap-southeast-2</code>) with{' '}
            <strong className="text-foreground">no overseas transfer</strong> of
            Confirmation of Aboriginality or genealogy records. Deleted live records may
            remain in encrypted, compliance-locked backups for up to 90 days before
            automatic expiry. Sensitive fields are envelope-encrypted under a dedicated
            key for each organisation, and organisations may hold their own encryption key
            and revoke access at any time. See{' '}
            <Link
              href="/key-custody"
              className="text-primary underline underline-offset-4"
            >
              key custody
            </Link>{' '}
            for who can see what and how key revocation works, and review the public{' '}
            <a
              href="https://github.com/jusso-dev/BlakPath/blob/main/docs/subprocessors.md"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              sub-processor register
            </a>{' '}
            for infrastructure providers, hosting regions, and 30-day change-notice
            commitments.
          </p>
        </section>

        <section aria-labelledby="privacy-rights" className="space-y-3">
          <h2 id="privacy-rights" className="text-foreground text-xl font-semibold">
            Access, correction, cultural safety, and complaints
          </h2>
          <p>
            To request access to your records (APP 12), ask for a correction (APP 13),
            withdraw a consent or application, or request a Sorry Business communication
            pause, contact the organisation holding your record. They have authority to
            act on your request and verify your identity safely.
          </p>
          <p>
            If you have raised a privacy concern with the organisation and it has not been
            resolved, you may escalate a complaint to the{' '}
            <strong className="text-foreground">
              Office of the Australian Information Commissioner (OAIC)
            </strong>{' '}
            via{' '}
            <a
              href="https://www.oaic.gov.au/privacy/privacy-complaints"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              oaic.gov.au
            </a>{' '}
            (phone 1300 363 992). Where your record is held by a state or territory
            council or public sector agency, you may escalate to the relevant state or
            territory regulator, including{' '}
            <a
              href="https://www.ipc.nsw.gov.au/"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              IPC NSW
            </a>{' '}
            (1800 472 679),{' '}
            <a
              href="https://www.oic.qld.gov.au/"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              OIC Queensland
            </a>{' '}
            (1800 642 753), or{' '}
            <a
              href="https://ovic.vic.gov.au/"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              OVIC Victoria
            </a>{' '}
            (1300 006 842).
          </p>
          <p>
            See also{' '}
            <Link href="/terms" className="text-primary underline underline-offset-4">
              Terms of use
            </Link>
            ,{' '}
            <Link
              href="/accessibility"
              className="text-primary underline underline-offset-4"
            >
              Accessibility
            </Link>
            , and{' '}
            <Link href="/support" className="text-primary underline underline-offset-4">
              Support
            </Link>
            .
          </p>
        </section>
      </div>
    </main>
  );
}

export default PrivacyPage;
