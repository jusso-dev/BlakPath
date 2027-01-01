// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import StaffError from '@/app/(staff)/error';
import { TENANT_KEY_UNAVAILABLE_MESSAGE } from '@/lib/encryption/errors';

describe('staff error boundary', () => {
  it('renders the locked-key view when Next.js production strips error.message and keeps digest', () => {
    const prodError = Object.assign(
      new Error(
        'An error occurred in the Server Components render. The specific message is omitted in production builds.',
      ),
      { digest: 'TENANT_KEY_UNAVAILABLE' },
    );

    const html = renderToStaticMarkup(<StaffError error={prodError} retry={vi.fn()} />);

    expect(html).toContain('Records are locked');
    expect(html).toContain(TENANT_KEY_UNAVAILABLE_MESSAGE.replaceAll("'", '&#x27;'));
    expect(html).not.toContain('Something went wrong');
  });

  it('renders the generic server error view for unrelated failures', () => {
    const error = Object.assign(new Error('Database timeout'), { digest: '123456789' });

    const html = renderToStaticMarkup(<StaffError error={error} retry={vi.fn()} />);

    expect(html).not.toContain('Records are locked');
    expect(html).toContain('123456789');
  });
});
