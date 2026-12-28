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

const navigation = vi.hoisted(() => ({ refresh: vi.fn(), push: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const fetchMock = vi.fn<typeof fetch>();

beforeEach(() => {
  navigation.refresh.mockClear();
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
const page = (change: Partial<OrganisationSettingsView> = {}) => (
  <OrganisationSettingsEditor
    initialSettings={settings(change)}
    initialDomains={[]}
    initialChecklist={{ items: [] }}
  />
);
function reply(body: unknown, status = 200) {
  fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(body), { status }));
}
const refuse = () => reply({ code: 'CONCURRENCY_CONFLICT', error: 'Changed.' }, 409);
const sent = (call: number) =>
  JSON.parse(String(fetchMock.mock.calls[call]?.[1]?.body)) as Record<string, unknown>;
const section = (name: string) => within(screen.getByRole('region', { name }));
const wording = () => screen.getByLabelText<HTMLTextAreaElement>('Wording');

describe('organisation settings someone else has changed', () => {
  it('keeps the edits, shows the saved wording, and replaces it only when asked', async () => {
    const { rerender, container } = render(page());
    fireEvent.change(wording(), { target: { value: 'My wording' } });
    refuse();
    fireEvent.click(section('Consent wording').getByRole('button', { name: 'Save' }));
    expect((await screen.findByRole('alert')).textContent).toMatch(/were not saved/);
    expect(sent(0)).toEqual({
      field: 'consentWording',
      value: { title: 'Consent', body: 'My wording' },
      expected: { title: 'Consent', body: 'Old wording' },
    });
    expect(navigation.refresh).toHaveBeenCalledTimes(1);

    const theirs = { title: 'Consent', version: '2027-01', body: 'Their wording' };
    rerender(page({ consentWording: theirs }));
    expect(wording().value).toBe('My wording');
    const saved = section('Saved section');
    expect(saved.getByText('Their wording')).toBeTruthy();
    expect(saved.getByText('Version 2027-01')).toBeTruthy();
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);

    const mine = { title: 'Consent', body: 'My wording' };
    reply({ settings: settings({ consentWording: mine }) });
    fireEvent.click(
      screen.getByRole('button', { name: 'Replace the saved section with mine' }),
    );
    expect(await screen.findByText('Saved.')).toBeTruthy();
    expect(sent(1)).toMatchObject({ expected: theirs });
    expect(screen.queryByRole('alert')).toBeNull();

    // Saving again straight away does not clash with this person's own save.
    reply({ settings: settings({ consentWording: mine }) });
    fireEvent.click(section('Consent wording').getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    expect(sent(2)).toMatchObject({ expected: mine });
  });

  it('can take the saved wording instead, leaving other sections alone', async () => {
    const { rerender } = render(page());
    const colour = () => screen.getByLabelText<HTMLInputElement>('Primary colour');
    fireEvent.change(colour(), { target: { value: '#000000' } });
    fireEvent.change(wording(), { target: { value: 'My wording' } });
    refuse();
    fireEvent.click(section('Consent wording').getByRole('button', { name: 'Save' }));
    await screen.findByRole('alert');
    rerender(page({ consentWording: { body: 'Their wording' } }));
    fireEvent.click(
      screen.getByRole('button', { name: 'Discard mine and use this one' }),
    );
    expect(wording().value).toBe('Their wording');
    expect(colour().value).toBe('#000000');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('can be saved again after the connection drops', async () => {
    render(page());
    fetchMock.mockRejectedValueOnce(new TypeError('offline'));
    const branding = section('Branding');
    fireEvent.click(branding.getByRole('button', { name: 'Save' }));
    expect(await branding.findByText('Could not save. Try again.')).toBeTruthy();
    expect(
      branding.getByRole<HTMLButtonElement>('button', { name: 'Save' }).disabled,
    ).toBe(false);
  });
});
