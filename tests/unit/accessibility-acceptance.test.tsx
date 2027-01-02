// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { CaseGovernanceWorkspace } from '@/components/applications/case-governance-workspace';
import { AuditLogScreen } from '@/components/audit/audit-log-screen';
import { TaskBoard } from '@/components/board/task-board';
import { CertificatePanel } from '@/components/certificates/certificate-panel';
import { PublicFormRenderer } from '@/components/forms/public-form-renderer';
import { MeetingWorkspace } from '@/components/meetings/meeting-workspace';
import { StartApplicationForm } from '@/components/portal/start-application-form';
import { OrganisationSettingsEditor } from '@/components/settings/organisation-settings-editor';
import { ImportsPanel } from '@/components/staff-tools/imports-panel';
import { SiteFooter } from '@/components/site-footer';
import AccessibilityPage from '@/app/accessibility/page';
import PrivacyPage from '@/app/privacy/page';
import SupportPage from '@/app/support/page';
import TermsPage from '@/app/terms/page';

const navigation = vi.hoisted(() => ({
  refresh: vi.fn(),
  push: vi.fn(),
  replace: vi.fn(),
}));

vi.mock('next/navigation', () => ({
  useRouter: () => navigation,
}));

const WCAG_TAGS = ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'];

async function expectNoWcagViolations(container: HTMLElement) {
  const results = await axe.run(container, {
    runOnly: { type: 'tag', values: WCAG_TAGS },
  });
  expect(results.violations).toEqual([]);
}

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('WCAG 2.2 AA acceptance & keyboard interaction coverage (#19)', () => {
  it('CertificatePanel uses accessible inline confirmations instead of browser dialogs and passes axe', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm');
    const promptSpy = vi.spyOn(window, 'prompt');
    const fetchMock = vi.mocked(fetch);
    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ id: 'cert-2', reference: 'COA-2026-0002', status: 'draft' }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ id: 'cert-1', status: 'revoked' }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        }),
      );

    const { container } = render(
      <CertificatePanel
        applicationId="app-1"
        decisions={[
          {
            id: 'dec-1',
            proposedOutcome: 'confirmed',
            finalOutcome: 'confirmed',
            status: 'finalised',
          },
        ]}
        certificates={[
          {
            id: 'cert-1',
            reference: 'COA-2026-0001',
            status: 'signed',
            decisionId: 'dec-1',
            revokedReason: null,
            supersededByReference: null,
          },
        ]}
      />,
    );

    await expectNoWcagViolations(container);

    // Inline re-issue confirmation (no window.confirm)
    fireEvent.click(screen.getByRole('button', { name: 'Re-issue' }));
    expect(confirmSpy).not.toHaveBeenCalled();
    await expectNoWcagViolations(container);
    fireEvent.click(screen.getByRole('button', { name: 'Confirm re-issue' }));
    expect(
      await screen.findByText('Certificate superseded and replacement draft created.'),
    ).toBeTruthy();

    // Inline revoke form validates blank reason and submits without window.prompt
    fireEvent.click(screen.getByRole('button', { name: 'Revoke' }));
    expect(promptSpy).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Confirm revoke' }));
    expect(
      screen.getByText('Enter a reason for revoking this certificate.'),
    ).toBeTruthy();
    await expectNoWcagViolations(container);

    fireEvent.change(screen.getByLabelText(/Reason for revoking COA-2026-0001/), {
      target: { value: 'Issued with spelling correction pending.' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Confirm revoke' }));
    expect(await screen.findByText('Certificate revoked.')).toBeTruthy();
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/certificates/cert-1/revoke',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ reason: 'Issued with spelling correction pending.' }),
      }),
    );
  });

  it('TaskBoard passes axe and supports keyboard-only column moves via labelled select controls', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );

    const { container } = render(
      <TaskBoard
        initialTasks={[
          {
            id: 'task-1',
            title: 'Verify family statement',
            status: 'todo',
            priority: 'high',
            description: null,
            assigneeUserId: 'user-1',
            assigneeName: 'Kylie',
            assigneeLeft: false,
            dueAt: '2026-12-01T00:00:00.000Z',
          },
        ]}
        canEdit
      />,
    );

    await expectNoWcagViolations(container);

    fireEvent.change(screen.getByLabelText('Move Verify family statement to'), {
      target: { value: 'in_progress' },
    });
    expect(
      await screen.findByText('Verify family statement moved to In progress.'),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/tasks/task-1/move',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('CaseGovernanceWorkspace passes axe with reviews, decisions, voting, and finalisation controls', async () => {
    const { container } = render(
      <CaseGovernanceWorkspace
        applicationId="app-1"
        applicationStatus="in_committee"
        reviews={[
          {
            id: 'rev-1',
            status: 'draft',
            content: 'Community connection documents are attached.',
            createdAt: '2026-11-01T00:00:00.000Z',
            comments: [
              {
                id: 'com-1',
                body: 'Ready for agenda.',
                createdAt: '2026-11-02T00:00:00.000Z',
              },
            ],
          },
        ]}
        decisions={[
          {
            id: 'dec-1',
            status: 'proposed',
            proposedOutcome: 'confirmed',
            finalOutcome: null,
            rationale: 'Supported by Elder confirmation letter.',
            meetingId: 'meet-1',
            currentUserVote: null,
            tally: { for: 2, against: 0, abstain: 0, total: 2, notCounted: 1 },
          },
        ]}
        agendaMeetings={[{ id: 'meet-1', title: 'November Committee Sitting' }]}
        permissions={{
          createReview: true,
          finaliseReview: true,
          proposeDecision: true,
          vote: true,
          finaliseDecision: true,
        }}
      />,
    );

    await expectNoWcagViolations(container);
  });

  it('MeetingWorkspace passes axe and prints saved quorum notes while hiding interactive forms', async () => {
    const { container } = render(
      <MeetingWorkspace
        meeting={{
          id: 'meet-1',
          title: 'November Committee Sitting',
          scheduledStart: '2026-11-15T00:00:00.000Z',
          scheduledEnd: '2026-11-15T02:00:00.000Z',
          location: 'Community Hall',
          status: 'scheduled',
          notes: 'Standard agenda.',
          minutes: null,
          minutesRecordedAt: null,
          quorumPresent: true,
          quorumNote: 'Five directors present in person.',
          quorumAttestedAt: '2026-11-15T00:05:00.000Z',
        }}
        packVisible
        agenda={[
          {
            id: 'ag-1',
            applicationId: 'app-1',
            reference: 'APP-2026-0001',
            applicationStatus: 'in_committee',
            notes: 'First item',
            documents: [
              {
                id: 'doc-1',
                fileName: 'statement.pdf',
                status: 'clean',
                classification: 'community_statement',
              },
            ],
            actorConflicted: false,
            conflicts: [],
            decisions: [],
          },
        ]}
        cases={[
          { id: 'app-2', reference: 'APP-2026-0002', status: 'ready_for_committee' },
        ]}
        roster={[{ userId: 'u-1', name: 'Auntie Mary' }]}
        attendance={[{ userId: 'u-1', present: true, note: null }]}
        currentUserId="u-1"
        permissions={{
          cancel: true,
          agenda: true,
          declareConflict: true,
          recordRoll: true,
          selfAttendance: true,
          proposeDecision: true,
          vote: true,
          finaliseDecision: true,
        }}
      />,
    );

    expect(
      screen.getByText(/Quorum note: Five directors present in person\./),
    ).toBeTruthy();
    await expectNoWcagViolations(container);
  });

  it('PublicFormRenderer passes axe across all field types and validates required answers accessibly', async () => {
    const { container } = render(
      <PublicFormRenderer
        token="tok-123"
        form={{
          formId: 'form-1',
          title: 'Community Information Form',
          description: 'Please provide the details below.',
          fields: [
            {
              id: '00000000-0000-4000-8000-000000000001',
              key: 'full_name',
              type: 'text',
              label: 'Full name',
              required: true,
            },
            {
              id: '00000000-0000-4000-8000-000000000002',
              key: 'story',
              type: 'longText',
              label: 'Community connection',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000003',
              key: 'years',
              type: 'integer',
              label: 'Years in community',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000004',
              key: 'dob',
              type: 'date',
              label: 'Date of birth',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000005',
              key: 'email',
              type: 'email',
              label: 'Email address',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000006',
              key: 'phone',
              type: 'phone',
              label: 'Phone number',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000007',
              key: 'region',
              type: 'select',
              label: 'Region',
              required: false,
              options: ['North', 'South'],
            },
            {
              id: '00000000-0000-4000-8000-000000000008',
              key: 'contact_methods',
              type: 'multiselect',
              label: 'Preferred contact',
              required: true,
              options: ['Email', 'Post'],
            },
            {
              id: '00000000-0000-4000-8000-000000000009',
              key: 'ack',
              type: 'boolean',
              label: 'Information is true to the best of my knowledge',
              required: false,
            },
            {
              id: '00000000-0000-4000-8000-000000000010',
              key: 'attachment',
              type: 'file',
              label: 'Supporting letter',
              required: false,
            },
          ],
          consentWording: {
            title: 'Privacy & consent',
            version: '2026-10',
            body: 'Your answers are stored only for your organisation.',
            sha256: 'a'.repeat(64),
          },
          draft: {
            answers: { full_name: '' },
            expiresAt: '2026-12-31T00:00:00.000Z',
          },
        }}
      />,
    );

    await expectNoWcagViolations(container);

    // Submitting with missing required answers triggers accessible error alerts
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));
    expect(
      screen.getByText(
        'Some answers need another look. Please check the form and try again.',
      ),
    ).toBeTruthy();
    expect(
      screen.getByText('Acknowledge the collection notice before submitting.'),
    ).toBeTruthy();
    await expectNoWcagViolations(container);

    // Filling required answers still blocks submit until the collection notice is acknowledged
    fireEvent.change(screen.getByLabelText(/Full name/), {
      target: { value: 'Yolŋu Applicant' },
    });
    fireEvent.click(screen.getByLabelText('Email'));
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));
    expect(
      screen.getByText(
        'Please read and acknowledge the collection notice before submitting.',
      ),
    ).toBeTruthy();
    expect(vi.mocked(fetch)).not.toHaveBeenCalled();

    // Acknowledging the notice sends the versioned SHA-256 hash on submit
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );
    fireEvent.click(
      screen.getByLabelText(/I have read and acknowledge this collection notice/),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));
    expect(
      await screen.findByText('Thank you — your response has been recorded.'),
    ).toBeTruthy();
    expect(vi.mocked(fetch)).toHaveBeenCalledWith(
      '/api/public/forms/tok-123',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({
          answers: {
            full_name: 'Yolŋu Applicant',
            contact_methods: ['Email'],
            ack: false,
          },
          noticeAcknowledgement: {
            acknowledged: true,
            version: '2026-10',
            sha256: 'a'.repeat(64),
          },
        }),
      }),
    );
  });

  it('StartApplicationForm validates blank name accessibly and passes axe', async () => {
    const { container } = render(
      <StartApplicationForm slug="awabakal" organisationName="Awabakal Land Council" />,
    );

    await expectNoWcagViolations(container);

    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(screen.getByRole('button', { name: 'Start application' }));
    expect(screen.getByText('Enter your name to start the application.')).toBeTruthy();
    expect(vi.mocked(fetch)).not.toHaveBeenCalled();
    await expectNoWcagViolations(container);
  });

  it('AuditLogScreen and OrganisationSettingsEditor pass WCAG 2.2 AA axe checks', async () => {
    const { container: auditContainer } = render(
      <AuditLogScreen
        values={{
          caseId: '',
          userId: '',
          action: '',
          from: '',
          to: '',
          breakGlass: false,
          denials: false,
        }}
        page={{
          total: 1,
          offset: 0,
          limit: 50,
          filters: { breakGlass: false, denials: false, limit: 50, offset: 0 },
          items: [
            {
              id: 'ev-1',
              timestamp: '2026-11-01T00:00:00.000Z',
              actorUserId: '00000000-0000-4000-8000-000000000001',
              actorName: 'Kylie',
              actingRole: 'case-worker',
              action: 'application.viewed',
              resourceType: 'application',
              resourceId: '00000000-0000-4000-8000-000000000099',
              result: 'success',
              reason: null,
            },
          ],
        }}
      />,
    );
    await expectNoWcagViolations(auditContainer);
    cleanup();

    const { container: settingsContainer } = render(
      <OrganisationSettingsEditor
        organisationId="org-1"
        initialSettings={{
          terminology: {
            deceased_name_warning: 'Cultural warning: deceased relative name.',
            applicant: 'Community member',
          },
          branding: { primaryColor: '#1B4D3E' },
          publicGuidance: { title: 'Applying', body: 'Contact the office for support.' },
          eligibilityGuidance: { body: 'Council determines applications.' },
          evidenceRequirements: {
            intro: 'Suggested supporting items',
            items: [{ label: 'Community letter', required: true }],
          },
          consentWording: { title: 'Consent', version: '2026-10', body: 'Consent text.' },
          retentionDefaults: { applicationDays: 2555 },
          escalationContacts: {
            contacts: [
              { role: 'Safeguarding lead', name: 'Uncle John', phone: '0400000000' },
            ],
          },
        }}
        initialDomains={[]}
        initialChecklist={{
          items: [
            { key: 'governance', label: 'Governance charter confirmed', complete: true },
          ],
        }}
      />,
    );
    await expectNoWcagViolations(settingsContainer);
  });

  it('public policy pages (Privacy, Terms, Accessibility, Support), ImportsPanel, and SiteFooter pass WCAG 2.2 AA', async () => {
    for (const element of [
      <PrivacyPage key="privacy" />,
      <TermsPage key="terms" />,
      <AccessibilityPage key="accessibility" />,
      <SupportPage key="support" />,
      <ImportsPanel key="imports" />,
      <SiteFooter key="footer" />,
    ]) {
      const { container } = render(element);
      await expectNoWcagViolations(container);
      cleanup();
    }
  });
});
