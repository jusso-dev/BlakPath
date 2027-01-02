import { useEffect } from 'react';
import Link from 'next/link';

export function TermsPage() {
  useEffect(() => {
    document.title = 'Terms of use · BlakPath';
  }, []);

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
    >
      <h1 className="text-3xl font-semibold tracking-tight">Terms of use</h1>
      <p className="text-muted-foreground mt-3 text-sm">
        Last reviewed: December 2026 · Conditions for using BlakPath.
      </p>

      <div className="text-muted-foreground mt-8 space-y-8 leading-7">
        <section aria-labelledby="terms-purpose" className="space-y-3">
          <h2 id="terms-purpose" className="text-foreground text-xl font-semibold">
            Purpose and human authority
          </h2>
          <p>
            BlakPath provides secure record-keeping, document handling, committee
            workflow, and certificate verification tools for authorised Aboriginal and
            Torres Strait Islander organisations. BlakPath never scores, ranks, predicts,
            or determines a person&rsquo;s Aboriginality.
          </p>
          <p>
            Each participating organisation remains solely responsible for its governance
            rules, eligibility criteria, cultural protocols, committee determinations,
            certificate issuance, and statutory privacy and record-keeping obligations.
          </p>
        </section>

        <section aria-labelledby="terms-access" className="space-y-3">
          <h2 id="terms-access" className="text-foreground text-xl font-semibold">
            Accounts, confidentiality, and acceptable use
          </h2>
          <ul className="list-disc space-y-2 pl-5">
            <li>
              Staff access is invite-only and scoped to the organisation and role granted
              by an organisation administrator. Do not share credentials, verification
              codes, or one-time form links with unauthorised people.
            </li>
            <li>
              Privileged actions require recent re-authentication (step-up) and are
              recorded on a tamper-evident audit trail.
            </li>
            <li>
              Do not attempt to access another organisation&rsquo;s records, bypass
              permission checks, upload malicious files, or run automated scraping against
              public verification or form links.
            </li>
          </ul>
        </section>

        <section aria-labelledby="terms-cultural-safety" className="space-y-3">
          <h2
            id="terms-cultural-safety"
            className="text-foreground text-xl font-semibold"
          >
            Cultural safety and respectful use
          </h2>
          <p>
            Staff and committee members must honour cultural-safety controls configured by
            their organisation, including deceased-person warnings on family records,
            Sorry Business communication pauses, and conflict-of-interest declarations.
          </p>
        </section>

        <section aria-labelledby="terms-verification" className="space-y-3">
          <h2 id="terms-verification" className="text-foreground text-xl font-semibold">
            Certificate verification and privacy
          </h2>
          <p>
            Public certificate verification confirms only whether a certificate code was
            issued, revoked, or superseded by the named organisation. For how information
            is protected and governed, see{' '}
            <Link href="/privacy" className="text-primary underline underline-offset-4">
              Privacy
            </Link>{' '}
            and{' '}
            <Link
              href="/key-custody"
              className="text-primary underline underline-offset-4"
            >
              Key custody
            </Link>
            . For help with an application or organisation process, visit{' '}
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

export default TermsPage;
