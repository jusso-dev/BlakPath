import { render, screen } from '@testing-library/react';
import { Check } from 'lucide-react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import Link from 'next/link';
import { MeetingCalendar } from '@/components/calendar/meeting-calendar';
import { StaffShell } from '@/components/staff/staff-shell';
import { MembershipInvitationAcceptance } from '@/components/tenancy/membership-invitation-acceptance';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Textarea } from '@/components/ui/textarea';

describe('UI primitives and migrated component invariants', () => {
  it('renders accessible Alert, Badge, Button, Card, Field, Input, and Textarea', () => {
    render(
      <MemoryRouter>
        <Card>
          <CardHeader>
            <CardTitle>Record details</CardTitle>
          </CardHeader>
          <CardContent>
            <Alert tone="info" title="Notice">
              Everything stays a recorded human act.
            </Alert>
            <Badge tone="success" icon={Check}>
              Recorded
            </Badge>
            <Field
              id="notes"
              label="Notes"
              description="Optional context"
              error="Required"
            >
              {(props) => <Textarea {...props} defaultValue="" />}
            </Field>
            <Field id="name" label="Name">
              {(props) => <Input {...props} defaultValue="Alex" />}
            </Field>
            <Button asChild>
              <Link href="/applications">Open applications</Link>
            </Button>
          </CardContent>
        </Card>
      </MemoryRouter>,
    );

    expect(screen.getByText('Notice')).toBeInTheDocument();
    expect(screen.getByText('Recorded')).toBeInTheDocument();
    expect(screen.getByLabelText('Notes')).toHaveAttribute('aria-invalid', 'true');
    expect(screen.getByLabelText('Name')).toHaveValue('Alex');
    expect(screen.getByRole('link', { name: 'Open applications' })).toHaveAttribute(
      'href',
      '/applications',
    );
  });

  it('gates Add calendar file behind canImportMeetings in MeetingCalendar', () => {
    const { rerender } = render(
      <MemoryRouter>
        <MeetingCalendar events={[]} canImportMeetings={false} />
      </MemoryRouter>,
    );
    expect(screen.queryByRole('button', { name: 'Add calendar file' })).toBeNull();

    rerender(
      <MemoryRouter>
        <MeetingCalendar events={[]} canImportMeetings />
      </MemoryRouter>,
    );
    expect(screen.getByRole('button', { name: 'Add calendar file' })).toBeInTheDocument();
  });

  it('preserves h1/h2 heading hierarchy in MembershipInvitationAcceptance', () => {
    render(
      <MemoryRouter>
        <MembershipInvitationAcceptance
          token="tok-123"
          preview={{
            organisationName: 'Wurundjeri Council',
            roleName: 'Intake Officer',
            emailHint: 'a***@example.org',
          }}
          signedIn={false}
          signedInEmail={null}
          emailVerified={false}
        />
      </MemoryRouter>,
    );

    expect(
      screen.getByRole('heading', { level: 1, name: 'Join Wurundjeri Council' }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole('heading', { level: 2, name: 'Create your account' }),
    ).toBeInTheDocument();
  });

  it('renders StaffShell with primary navigation and organisation switcher without injecting inline styles', async () => {
    const originalFetch = globalThis.fetch;
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ unreadCount: 0, items: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })) as typeof fetch;

    try {
      const stylesBefore = document.querySelectorAll('style').length;
      render(
        <MemoryRouter initialEntries={['/dashboard']}>
          <StaffShell
            organisations={[
              { organisationId: 'org-1', organisationName: 'Demo Council', slug: 'demo' },
              {
                organisationId: 'org-2',
                organisationName: 'Other Council',
                slug: 'other',
              },
            ]}
            activeOrganisationId="org-1"
            tools={[{ href: '/audit', label: 'Audit trail' }]}
          />
        </MemoryRouter>,
      );

      expect(
        screen.getByRole('navigation', { name: 'Primary navigation' }),
      ).toBeInTheDocument();
      expect(
        screen.getByRole('navigation', { name: 'Organisation tools' }),
      ).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'Dashboard' })).toHaveAttribute(
        'aria-current',
        'page',
      );
      expect(document.querySelectorAll('style').length).toBe(stylesBefore);
    } finally {
      globalThis.fetch = originalFetch;
    }
  });
});
