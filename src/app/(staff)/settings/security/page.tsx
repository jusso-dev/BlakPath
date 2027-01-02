import type { Metadata } from 'next';
import Link from 'next/link';

import { SecuritySettings } from '@/components/auth/security-settings';
import { Button } from '@/components/ui/button';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { SETTINGS_LINKS, visibleLinks } from '@/lib/navigation/staff-tools';

/**
 * Account security settings (RSC wrapper).
 *
 * This is a thin server component: all of the security controls are inherently
 * interactive (they call the browser auth client, read reactive session state
 * and handle sensitive one-time secrets), so the work lives in the client
 * component. The wrapper only sets the page heading and metadata.
 */
export const metadata: Metadata = {
  title: 'Account security — BlakPath',
};

export default async function SecuritySettingsPage() {
  // Your own security needs no permission, so the page still shows without these.
  const links = await withRequestTenant((ctx) =>
    visibleLinks(SETTINGS_LINKS, ctx.permissions),
  ).catch(() => []);

  return (
    <section aria-labelledby="security-heading" className="mt-6 max-w-2xl">
      <h1 id="security-heading" className="text-2xl font-semibold tracking-tight">
        Account security
      </h1>
      <p className="text-muted-foreground mt-2">
        Add extra protection to your account with two-step verification and passkeys.
      </p>
      {links.length > 0 ? (
        <div className="mt-4 flex flex-wrap gap-2">
          {links.map(({ href, label }) => (
            <Button key={href} asChild variant="outline" size="sm">
              <Link href={href}>{label}</Link>
            </Button>
          ))}
        </div>
      ) : null}
      <div className="mt-8">
        <SecuritySettings />
      </div>
    </section>
  );
}
