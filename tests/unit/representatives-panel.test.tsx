// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { RepresentativesPanel } from '@/components/staff-tools/representatives-panel';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const people = [
  { id: 'kylie', name: 'Kylie', email: null },
  { id: 'may-1', name: 'May', email: 'may@example.test' },
  { id: 'may-2', name: 'May', email: 'aunty@example.test' },
];
const grant = (id: string, change: object = {}) => ({
  id,
  purpose: 'representative-access',
  method: 'signed_form',
  status: 'granted',
  grantedAt: '2026-12-01T00:00:00.000Z',
  expiresAt: null,
  revokedAt: null,
  ...change,
});
const reply = (body: unknown, status = 200) =>
  vi.mocked(fetch).mockResolvedValueOnce(Response.json(body, { status }));
const choose = (label: RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const submit = () =>
  screen.getByRole<HTMLButtonElement>('button', {
    name: 'Request representative access',
  });

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('recording a representative', () => {
  it('finds the live agreement for the person chosen by name', async () => {
    const { container } = render(<RepresentativesPanel items={[]} people={people} />);
    expect(
      screen.getAllByRole('option', { name: 'May (aunty@example.test)' }),
    ).toHaveLength(2);
    reply({
      consents: [
        grant('older'),
        grant('newest', { grantedAt: '2026-12-20T00:00:00.000Z' }),
        grant('withdrawn', {
          status: 'withdrawn',
          revokedAt: '2026-12-21T00:00:00.000Z',
        }),
        grant('expired', { expiresAt: '2020-01-01T00:00:00.000Z' }),
        grant('other', { purpose: 'evidence-handling' }),
      ],
    });
    choose(/^Person being represented/, 'kylie');
    const relied = await screen.findByLabelText<HTMLSelectElement>(
      /^Agreement it relies on/,
    );
    expect([...relied.options].map((option) => option.value)).toEqual([
      'newest',
      'older',
    ]);

    choose(/^Representative/, 'may-2');
    choose(/^Why this person may act/, 'Her aunt');
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);
    reply({ authorisation: {} }, 201);
    fireEvent.click(submit());
    await screen.findByText(/stays pending until you activate it/);
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[1]?.[1]?.body))).toEqual({
      subjectUserId: 'kylie',
      representativeUserId: 'may-2',
      purpose: 'Her aunt',
      consentRecordId: 'newest',
    });
  });

  it('says what to do when they have not agreed yet', async () => {
    render(<RepresentativesPanel items={[]} people={people} />);
    reply({ consents: [grant('other', { purpose: 'evidence-handling' })] });
    choose(/^Person being represented/, 'kylie');
    expect(await screen.findByText(/No current agreement found/)).toBeTruthy();
    expect(submit().disabled).toBe(true);
  });

  it('ignores a slow answer about someone chosen earlier', async () => {
    render(<RepresentativesPanel items={[]} people={people} />);
    let answer: (response: Response) => void = () => undefined;
    vi.mocked(fetch).mockReturnValueOnce(new Promise((resolve) => (answer = resolve)));
    choose(/^Person being represented/, 'may-1');
    expect(screen.getByText('Checking their agreement…')).toBeTruthy();
    reply({ consents: [grant('for-kylie')] });
    // The menu still works while the first answer is on its way.
    choose(/^Person being represented/, 'kylie');
    const relied = await screen.findByLabelText<HTMLSelectElement>(
      /^Agreement it relies on/,
    );
    answer(Response.json({ consents: [grant('for-may')] }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(relied.value).toBe('for-kylie');
  });

  it('names both people before anyone activates access', () => {
    render(
      <RepresentativesPanel
        people={people}
        items={[
          {
            id: 'auth-1',
            subjectName: 'Kylie',
            representativeName: 'May',
            purpose: 'Her aunt',
            status: 'pending',
            expiresAt: null,
          },
        ]}
      />,
    );
    expect(screen.getByText('May, for Kylie')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Activate access' })).toBeTruthy();
  });
});
