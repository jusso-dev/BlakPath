import { useEffect } from 'react';
import Link from 'next/link';

export function AccessibilityPage() {
  useEffect(() => {
    document.title = 'Accessibility · BlakPath';
  }, []);

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
    >
      <h1 className="text-3xl font-semibold tracking-tight">Accessibility</h1>
      <p className="text-muted-foreground mt-3 text-sm">
        Last reviewed: December 2026 · Target standard: WCAG 2.2 Level AA.
      </p>

      <div className="text-muted-foreground mt-8 space-y-8 leading-7">
        <section aria-labelledby="a11y-status" className="space-y-3">
          <h2 id="a11y-status" className="text-foreground text-xl font-semibold">
            Conformance target and scope
          </h2>
          <p>
            BlakPath is designed and tested against{' '}
            <strong className="text-foreground">WCAG 2.2 Level AA</strong> across public
            information pages, certificate verification, tokenised public forms, the
            applicant portal, staff casework, committee meetings, task boards, settings,
            and platform operator screens.
          </p>
        </section>

        <section aria-labelledby="a11y-measures" className="space-y-3">
          <h2 id="a11y-measures" className="text-foreground text-xl font-semibold">
            Measures built into BlakPath
          </h2>
          <ul className="list-disc space-y-2 pl-5">
            <li>
              <strong className="text-foreground">Keyboard-first navigation:</strong> skip
              links, visible focus outlines, logical tab order, keyboard-accessible column
              move controls alongside drag-and-drop on work boards, and inline
              confirmations rather than native browser dialogs.
            </li>
            <li>
              <strong className="text-foreground">Clear labels and live feedback:</strong>{' '}
              programmatically associated form labels, inline error messaging with focus
              management, polite status announcements, and assertive alerts for errors.
            </li>
            <li>
              <strong className="text-foreground">Never colour alone:</strong> status
              badges pair colour with icons and text labels, and charts include text
              descriptions.
            </li>
            <li>
              <strong className="text-foreground">Language and print support:</strong>{' '}
              Unicode Noto Sans typography in printed certificates and correspondence
              letters for Aboriginal names and orthographies, plus clean print layouts for
              case and meeting summaries.
            </li>
          </ul>
        </section>

        <section aria-labelledby="a11y-limitations" className="space-y-3">
          <h2 id="a11y-limitations" className="text-foreground text-xl font-semibold">
            Testing, review cadence, and known limitations
          </h2>
          <p>
            This statement was last reviewed in{' '}
            <strong className="text-foreground">December 2026</strong> and is reviewed at
            least annually and before major releases. Automated WCAG 2.2 AA checks (
            <code>axe-core</code>) and keyboard-only interaction tests run continuously on
            pull requests across public, applicant, and staff journeys.
          </p>
          <ul className="list-disc space-y-2 pl-5">
            <li>
              <strong className="text-foreground">
                Downloaded PDF certificates and letters:
              </strong>{' '}
              rely on your PDF viewer&rsquo;s assistive-technology support. Every
              certificate can also be verified on the web at{' '}
              <Link href="/verify" className="text-primary underline underline-offset-4">
                Verify a certificate
              </Link>
              , and correspondence is available as accessible HTML via the correspondence
              portal link.
            </li>
            <li>
              <strong className="text-foreground">
                Automated browser coverage (Chromium):
              </strong>{' '}
              continuous automated checks currently execute in Chromium; manual
              cross-browser and screen-reader testing (VoiceOver with Safari on macOS/iOS,
              and NVDA with Chrome on Windows) is performed as a release gate.
            </li>
            <li>
              <strong className="text-foreground">Assisted usability reviews:</strong>{' '}
              automated testing cannot replace plain-language and assistive-technology
              review with representative community users, which remains an ongoing release
              milestone prior to broad rollout.
            </li>
          </ul>
        </section>

        <section aria-labelledby="a11y-help" className="space-y-3">
          <h2 id="a11y-help" className="text-foreground text-xl font-semibold">
            Feedback contact and requesting assistance
          </h2>
          <p>
            If anything in BlakPath is difficult to use with a keyboard, screen reader,
            magnifier, voice control, or another assistive technology, ask the
            organisation administering your application for immediate help or an
            alternative way to complete the task (for example, assisted phone or in-person
            intake).
          </p>
          <p>
            To report a platform accessibility barrier directly to the BlakPath
            maintainers, use the contact guidance on{' '}
            <Link href="/support" className="text-primary underline underline-offset-4">
              Support
            </Link>{' '}
            or submit a non-personal barrier report via the{' '}
            <a
              href="https://github.com/jusso-dev/BlakPath/issues"
              rel="noreferrer"
              className="text-primary underline underline-offset-4"
            >
              BlakPath repository issue tracker
            </a>
            . Please include the page address, the browser and assistive technology you
            used, and what prevented you from completing the task &mdash;{' '}
            <strong className="text-foreground">
              do not include personal, genealogy, or application details
            </strong>
            . Accessibility barrier reports are acknowledged within 3 business days and
            WCAG 2.2 A/AA failures on supported journeys are treated as release blockers.
          </p>
        </section>
      </div>
    </main>
  );
}

export default AccessibilityPage;
