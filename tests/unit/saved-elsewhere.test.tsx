// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  TemplateEditor,
  type TemplateEditorItem,
} from '@/components/correspondence/template-editor';
import { FormBuilder } from '@/components/forms/form-builder';

/** Two people editing the same form or letter template. */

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

function reply(body: unknown, status = 200) {
  fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(body), { status }));
}
const refuse = () => reply({ code: 'CONCURRENCY_CONFLICT', error: 'Changed.' }, 409);
function sent(call: number): Record<string, unknown> {
  return JSON.parse(String(fetchMock.mock.calls[call]?.[1]?.body)) as Record<
    string,
    unknown
  >;
}
async function axeViolations(container: HTMLElement): Promise<string[]> {
  const results = await axe.run(container, {
    rules: { 'color-contrast': { enabled: false } }, // jsdom has no layout
  });
  return results.violations.map((violation) => violation.id);
}
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const refreshed = (times: number) =>
  waitFor(() => expect(navigation.refresh).toHaveBeenCalledTimes(times));

describe('a form someone else has changed', () => {
  const page = (revision: string, title: string) => (
    <FormBuilder
      formId="form-1"
      revision={revision}
      initialTitle={title}
      initialDescription={null}
      initialFields={[
        {
          id: '0190a000-0000-7000-8000-000000000001',
          key: 'line',
          label: 'Family line',
          type: 'text',
          required: true,
        },
      ]}
    />
  );
  const title = () => screen.getByLabelText<HTMLInputElement>(/form title/i);

  it('keeps the edits, shows the saved form, and replaces it only when asked', async () => {
    const { rerender, container } = render(page('r1', 'Old title'));
    fireEvent.change(title(), { target: { value: 'My title' } });
    refuse();
    press('Save');
    expect((await screen.findByRole('alert')).textContent).toMatch(/were not saved/);
    expect(sent(0)).toMatchObject({ title: 'My title', seenRevision: 'r1' });
    // Nothing to compare with until the newer copy arrives.
    expect(screen.queryByRole('region', { name: 'Saved form' })).toBeNull();

    rerender(page('r2', 'Their title'));
    expect(title().value).toBe('My title');
    expect(screen.getByRole('region', { name: 'Saved form' }).textContent).toContain(
      'Their title',
    );
    expect(await axeViolations(container)).toEqual([]);

    reply({ revision: 'r3' });
    press('Replace the saved form with mine');
    expect(await screen.findByText('Saved.')).toBeTruthy();
    expect(sent(1)).toMatchObject({ title: 'My title', seenRevision: 'r2' });
    expect(screen.queryByRole('alert')).toBeNull();

    // Saving again straight away does not clash with this person's own save.
    reply({ revision: 'r4' });
    press('Save');
    await refreshed(3);
    expect(sent(2)).toMatchObject({ seenRevision: 'r3' });
  });

  it('can take the saved form instead', async () => {
    const { rerender } = render(page('r1', 'Old title'));
    fireEvent.change(title(), { target: { value: 'My title' } });
    refuse();
    press('Save');
    await refreshed(1);
    rerender(page('r2', 'Their title'));
    press('Discard mine and use this one');
    expect(title().value).toBe('Their title');
    expect(screen.queryByRole('alert')).toBeNull();
    reply({ revision: 'r3' });
    press('Save');
    await refreshed(2);
    expect(sent(1)).toMatchObject({ title: 'Their title', seenRevision: 'r2' });
  });
});

describe('a letter template someone else has changed', () => {
  const page = (change: Partial<TemplateEditorItem>) => (
    <TemplateEditor
      templates={[
        {
          id: 'tpl-1',
          name: 'Outcome',
          kind: 'outcome',
          subjectTemplate: 'Subject',
          bodyTemplate: 'Old wording',
          active: true,
          revision: 'r1',
          ...change,
        },
      ]}
    />
  );
  const letter = () => screen.getByLabelText<HTMLTextAreaElement>('Letter template');

  it('keeps the edits, shows the saved wording, and replaces it only when asked', async () => {
    const { rerender, container } = render(page({}));
    fireEvent.change(letter(), { target: { value: 'My wording' } });
    refuse();
    press('Save changes');
    expect((await screen.findByRole('alert')).textContent).toMatch(/were not saved/);
    expect(sent(0)).toMatchObject({ bodyTemplate: 'My wording', seenRevision: 'r1' });

    rerender(page({ revision: 'r2', bodyTemplate: 'Their wording', active: false }));
    expect(letter().value).toBe('My wording');
    const saved = screen.getByRole('region', { name: 'Saved template' });
    expect(saved.textContent).toContain('Their wording');
    expect(saved.textContent).toContain('not active');
    expect(await axeViolations(container)).toEqual([]);

    reply({ revision: 'r3' });
    press('Replace the saved template with mine');
    await refreshed(2);
    expect(sent(1)).toMatchObject({ bodyTemplate: 'My wording', seenRevision: 'r2' });
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
  });

  it('shows the saved wording when it reached the page before the save', async () => {
    const { rerender } = render(page({}));
    fireEvent.change(letter(), { target: { value: 'My wording' } });
    // Saving another template refreshed the list.
    rerender(page({ revision: 'r2', bodyTemplate: 'Their wording' }));
    refuse();
    press('Save changes');
    expect(await screen.findByRole('region', { name: 'Saved template' })).toBeTruthy();
    expect(sent(0)).toMatchObject({ seenRevision: 'r1' });
    reply({ revision: 'r3' });
    press('Replace the saved template with mine');
    await refreshed(2);
    expect(sent(1)).toMatchObject({ bodyTemplate: 'My wording', seenRevision: 'r2' });
  });

  it('can take the saved wording instead', async () => {
    const { rerender } = render(page({}));
    fireEvent.change(letter(), { target: { value: 'My wording' } });
    refuse();
    press('Save changes');
    await refreshed(1);
    rerender(page({ revision: 'r2', bodyTemplate: 'Their wording' }));
    press('Discard mine and use this one');
    expect(letter().value).toBe('Their wording');
    expect(screen.queryByRole('alert')).toBeNull();
  });
});
