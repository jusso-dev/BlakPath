import { useEffect } from 'react';
import { Link } from 'react-router-dom';
import { SecuritySettings } from '@/components/auth/security-settings';
import { Button } from '@/components/ui/button';

/**
 * Account security settings.
 *
 * All security controls are interactive (calling the browser auth client,
 * reading reactive session state and handling sensitive one-time secrets),
 * so the wrapper sets the page heading, navigation links, and document title.
 */
export function SettingsSecurityPage() {
  useEffect(() => {
    document.title = 'Account security — BlakPath';
  }, []);

  return (
    <section
      aria-labelledby="security-heading"
      className="mx-auto mt-6 w-full max-w-2xl px-4 py-2 sm:px-6"
    >
      <h1 id="security-heading" className="text-2xl font-semibold tracking-tight">
        Account security
      </h1>
      <p className="text-muted-foreground mt-2">
        Add extra protection to your account with two-step verification and passkeys.
      </p>
      <div className="mt-4 flex flex-wrap gap-2">
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/people">Manage people and access</Link>
        </Button>
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/organisation">Organisation settings</Link>
        </Button>
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/encryption-keys">Encryption keys</Link>
        </Button>
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/correspondence">Letter templates</Link>
        </Button>
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/certificate">Certificate template</Link>
        </Button>
      </div>
      <div className="mt-8">
        <SecuritySettings />
      </div>
    </section>
  );
}

export default SettingsSecurityPage;
