import { test as base, expect, type Page } from '@playwright/test';

/**
 * Collect Content-Security-Policy violations reported by a page.
 * Playwright's own init script is injected outside the page CSP.
 */
export async function watchForCspViolations(page: Page): Promise<string[]> {
  const violations: string[] = [];
  page.on('console', (message) => {
    const text = message.text();
    if (text.startsWith('CSP_VIOLATION ')) violations.push(text);
  });
  await page.addInitScript(() => {
    addEventListener('securitypolicyviolation', (event) => {
      const sample = event.sample ? ` sample=${event.sample.slice(0, 80)}` : '';
      console.error(
        `CSP_VIOLATION ${event.violatedDirective} blocked=${event.blockedURI}${sample}`,
      );
    });
  });
  return violations;
}

/** Fail the test when any CSP violation was observed on the page. */
export function expectNoCspViolations(violations: readonly string[]): void {
  expect(violations, violations.join('\n')).toEqual([]);
}

/**
 * Fail a browser test when the document reports a Content-Security-Policy
 * violation. Playwright's own init script is injected outside the page CSP.
 */
export const test = base.extend({
  page: async ({ page }, run) => {
    const violations = await watchForCspViolations(page);
    await run(page);
    expectNoCspViolations(violations);
  },
});

export { expect };
