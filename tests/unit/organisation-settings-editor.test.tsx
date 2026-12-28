// @vitest-environment jsdom
import axe from 'axe-core';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { OrganisationSettingsEditor } from '@/components/settings/organisation-settings-editor';
import type { OrganisationSettingsView } from '@/domains/organisation-settings';

/** Two administrators editing the same organisation settings. */

vi.mock('next/navigation', () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

const fetchMock = vi.fn<typeof fetch>();

beforeEach(() => {
  fetchMock.mockReset();
  vi.stubGlobal('fetch', fetchMock);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function settings(change: Partial<OrganisationSettingsView>): OrganisationSettingsView {
  return {
    terminology: { applicant: 'Community member' },
    branding: { primaryColor: '#1B4D3E' },
    publicGuidance: { body: 'Public words' },
    eligibilityGuidance: null,
    evidenceRequirements: { items: [{ label: 'Letter', required: true }] },
    consentWording: { title: 'Consent', body: 'Old wording' },
    retentionDefaults: { applicationDays: 2555 },
    escalationContacts: { contacts: [{ role: 'Lead', name: 'Kylie' }] },
    ...change,
  };
}
const page = () => (
  <OrganisationSettingsEditor
    organisationId="org-1"
    initialSettings={settings({})}
    initialDomains={[]}
    initialChecklist={{ items: [] }}
  />
);
function reply(body: unknown, status = 200) {
  fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(body), { status }));
}
/** A refused save, then the read of what is saved now. */
function refuse(change: Partial<OrganisationSettingsView>, organisationId = 'org-1') {
  reply({ code: 'CONCURRENCY_CONFLICT', error: 'Changed.' }, 409);
  reply({ organisationId, settings: settings(change) });
}
const sent = (call: number) =>
  JSON.parse(String(fetchMock.mock.calls[call]?.[1]?.body)) as Record<string, unknown>;
const section = (name: string) => within(screen.getByRole('region', { name }));
const wording = () => screen.getByLabelText<HTMLTextAreaElement>('Wording');

const save = (name: string) =>
  fireEvent.click(section(name).getByRole('button', { name: 'Save' }));
const REPLACE = 'Replace the saved section with mine';
const DISCARD = 'Discard mine and use this one';

describe('organisation settings someone else has changed', () => {
  const theirs = { title: 'Consent', version: '2027-01', body: 'Their wording' };
  const mine = { title: 'Consent', body: 'My wording' };

  it('keeps the edits, shows the saved wording, and replaces it only when asked', async () => {
    const { container } = render(page());
    fireEvent.change(wording(), { target: { value: 'My wording' } });
    refuse({ consentWording: theirs });
    save('Consent wording');
    const saved = within(await screen.findByRole('region', { name: 'Saved section' }));
    expect(screen.getByRole('alert').textContent).toMatch(/were not saved/);
    expect(sent(0)).toEqual({
      field: 'consentWording',
      value: mine,
      expected: { title: 'Consent', body: 'Old wording' },
      organisationId: 'org-1',
    });
    expect(wording().value).toBe('My wording');
    expect(saved.getByText('Their wording')).toBeTruthy();
    expect(saved.getByText('Version 2027-01')).toBeTruthy();
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);

    // Until the replacement is answered, neither copy can be called the kept one.
    let answer: (response: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((resolve) => (answer = resolve)));
    fireEvent.click(screen.getByRole('button', { name: REPLACE }));
    expect(
      screen.getByRole<HTMLButtonElement>('button', { name: DISCARD }).disabled,
    ).toBe(true);
    answer(
      new Response(JSON.stringify({ settings: settings({ consentWording: mine }) })),
    );
    expect(await screen.findByText('Saved.')).toBeTruthy();
    expect(sent(2)).toMatchObject({ expected: theirs });
    expect(screen.queryByRole('alert')).toBeNull();

    // Saving again straight away does not clash with this person's own save.
    reply({ settings: settings({ consentWording: mine }) });
    save('Consent wording');
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(4));
    expect(sent(3)).toMatchObject({ expected: mine });
  });

  it('can take the saved wording instead, leaving other sections alone', async () => {
    render(page());
    const colour = () => screen.getByLabelText<HTMLInputElement>('Primary colour');
    fireEvent.change(colour(), { target: { value: '#000000' } });
    fireEvent.change(wording(), { target: { value: 'My wording' } });
    refuse({ consentWording: theirs });
    save('Consent wording');
    fireEvent.click(await screen.findByRole('button', { name: DISCARD }));
    expect(wording().value).toBe('Their wording');
    expect(colour().value).toBe('#000000');
    expect(screen.queryByRole('alert')).toBeNull();
    reply({ settings: settings({ consentWording: theirs }) });
    save('Consent wording');
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    expect(sent(2)).toMatchObject({ expected: theirs });
  });

  it('keeps the edits when the saved copy cannot be read, and tries again', async () => {
    render(page());
    fireEvent.change(wording(), { target: { value: 'My wording' } });
    reply({ code: 'CONCURRENCY_CONFLICT' }, 409);
    reply({ error: 'Unavailable' }, 503);
    save('Consent wording');
    await screen.findByText(/newer copy could not be loaded/);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    expect(wording().value).toBe('My wording');
    expect(screen.queryByRole('button', { name: REPLACE })).toBeNull();
    refuse({ consentWording: theirs });
    await waitFor(() => {
      save('Consent wording');
      expect(fetchMock.mock.calls.length).toBeGreaterThan(2);
    });
    expect(await screen.findByRole('button', { name: REPLACE })).toBeTruthy();
  });

  it('never offers to replace the settings of another organisation', async () => {
    render(page());
    refuse({ consentWording: theirs }, 'org-2');
    save('Consent wording');
    await screen.findByText(/newer copy could not be loaded/);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    expect(screen.queryByText('Their wording')).toBeNull();
    expect(screen.queryByRole('button', { name: REPLACE })).toBeNull();

    cleanup();
    render(page());
    reply({ code: 'ORGANISATION_CHANGED', error: 'You have switched.' }, 409);
    save('Consent wording');
    expect(await screen.findByText('You have switched.')).toBeTruthy();
  });

  it('can be saved again after the connection drops', async () => {
    render(page());
    fetchMock.mockRejectedValueOnce(new TypeError('offline'));
    save('Branding');
    const branding = section('Branding');
    expect(await branding.findByText('Could not save. Try again.')).toBeTruthy();
    expect(
      branding.getByRole<HTMLButtonElement>('button', { name: 'Save' }).disabled,
    ).toBe(false);
  });
});
