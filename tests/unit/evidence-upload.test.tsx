// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { renderToString } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { EvidenceUpload } from '@/components/portal/evidence-upload';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const upload = (applicationSent = true) => (
  <EvidenceUpload
    applicationId="app-1"
    inputId="file"
    label="Upload supporting evidence"
    applicationSent={applicationSent}
  />
);
beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('sending a document from the portal', () => {
  it('cannot be used until the page is ready, when a chosen file would be missed', () => {
    const page = document.createElement('div');
    page.innerHTML = renderToString(upload());
    expect(page.querySelector('input')?.disabled).toBe(true);
    expect(page.querySelector('button')?.disabled).toBe(true);
  });

  it.each([
    [true, /Your file has been sent/],
    [false, /You still need to send your application/],
  ])('says what is left to do (application sent: %s)', async (sent, message) => {
    render(upload(sent));
    vi.mocked(fetch)
      .mockResolvedValueOnce(
        Response.json({
          evidence: { id: 'e-1' },
          upload: { url: 'https://s3', headers: {} },
        }),
      )
      .mockResolvedValueOnce(new Response(null, { status: 200 }))
      .mockResolvedValueOnce(Response.json({}));
    fireEvent.change(screen.getByLabelText('Upload supporting evidence'), {
      target: { files: [new File(['x'], 'letter.pdf', { type: 'application/pdf' })] },
    });
    // jsdom does not count a file set by a test as filling a required box, so it
    // would stop the button's own click.
    fireEvent.submit(
      screen.getByRole('button', { name: 'Send document' }).closest('form')!,
    );
    expect(await screen.findByText(message)).toBeTruthy();
    expect(vi.mocked(fetch).mock.calls.map(([url]) => url)).toEqual([
      '/api/applications/app-1/evidence',
      'https://s3',
      '/api/evidence/e-1/complete',
    ]);
  });
});
