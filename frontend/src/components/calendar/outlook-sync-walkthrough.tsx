import { CalendarPlus, EyeOff, Link2, ShieldCheck, Wrench, X } from 'lucide-react';
import { Button } from '@/components/ui/button';

export interface OutlookSyncWalkthroughProps {
  /** Optional callback to collapse the walkthrough panel. */
  onClose?: () => void;
}

/**
 * Plain Australian English guide explaining how bilateral Microsoft Outlook
 * calendar sync works in BlakPath, what stays confidential, and how to recover
 * from common sync issues.
 */
export function OutlookSyncWalkthrough({ onClose }: OutlookSyncWalkthroughProps) {
  return (
    <section
      id="outlook-sync-walkthrough"
      aria-label="How Microsoft Outlook calendar sync works"
      className="border-border bg-surface-muted/70 rounded-lg border p-4 text-sm"
    >
      <div className="flex items-start justify-between gap-3">
        <div>
          <h3 className="text-foreground text-sm font-semibold">
            How Outlook calendar sync works
          </h3>
          <p className="text-muted-foreground mt-0.5 text-xs">
            A quick guide to connecting your mailbox safely and keeping committee records
            confidential.
          </p>
        </div>
        {onClose ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={onClose}
            aria-label="Hide how it works guide"
            className="h-8 px-2 text-xs"
          >
            <X className="size-3.5" aria-hidden="true" />
            <span>Hide</span>
          </Button>
        ) : null}
      </div>

      <ol className="mt-4 space-y-3">
        <li className="flex gap-3">
          <Link2 className="text-primary mt-0.5 size-4 shrink-0" aria-hidden="true" />
          <div>
            <p className="text-foreground font-medium">1. Connecting your account</p>
            <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">
              Sign in once on Microsoft&rsquo;s secure sign-in screen with your Microsoft
              365 or Outlook work account. BlakPath never sees your Microsoft password.
              Each staff member connects their own mailbox, and you can switch accounts or
              disconnect at any time.
            </p>
          </div>
        </li>

        <li className="flex gap-3">
          <CalendarPlus
            className="text-primary mt-0.5 size-4 shrink-0"
            aria-hidden="true"
          />
          <div>
            <p className="text-foreground font-medium">
              2. Choosing a dedicated calendar
            </p>
            <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">
              We recommend creating a dedicated <strong>BlakPath</strong> calendar in
              Outlook using the option in your sync settings. That keeps synced committee
              sittings and events neatly separated from your personal diary, though you
              can choose any editable calendar in your Outlook account.
            </p>
          </div>
        </li>

        <li className="flex gap-3">
          <ShieldCheck
            className="text-status-success mt-0.5 size-4 shrink-0"
            aria-hidden="true"
          />
          <div>
            <p className="text-foreground font-medium">
              3. What stays strictly confidential inside BlakPath
            </p>
            <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">
              Only basic scheduling details — title, start and end time, location, and
              general calendar notes — are shared with Outlook. Committee minutes,
              confidential notes, committee packs, decisions, and applicant or grant
              details <strong>never leave BlakPath</strong>.
            </p>
          </div>
        </li>

        <li className="flex gap-3">
          <EyeOff className="text-primary mt-0.5 size-4 shrink-0" aria-hidden="true" />
          <div>
            <p className="text-foreground font-medium">4. Private Outlook appointments</p>
            <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">
              When syncing from Outlook into BlakPath, appointments marked{' '}
              <strong>Private</strong> in Outlook are imported as{' '}
              <strong>&ldquo;Busy (Outlook)&rdquo;</strong> with no subject, location, or
              notes — unless you turn that protection off in settings.
            </p>
          </div>
        </li>

        <li className="flex gap-3">
          <Wrench className="text-primary mt-0.5 size-4 shrink-0" aria-hidden="true" />
          <div>
            <p className="text-foreground font-medium">
              5. Troubleshooting and safeguards
            </p>
            <ul className="text-muted-foreground mt-1 list-disc space-y-1 pl-4 text-xs leading-relaxed">
              <li>
                <strong>Reconnect required:</strong> If your Microsoft password changes,
                your organisation revokes access, or a sign-in token expires, select{' '}
                <strong>Reconnect Outlook</strong> to restore syncing without losing your
                settings.
              </li>
              <li>
                <strong>Committee records are protected:</strong> Deleting or cancelling a
                synced committee meeting in Outlook never deletes the committee meeting,
                agenda, or minutes in BlakPath.
              </li>
              <li>
                <strong>Sync timing:</strong> Changes usually sync within seconds via
                Microsoft webhooks, backed up by a 10-minute background check. Use{' '}
                <strong>Sync now</strong> for an immediate check or{' '}
                <strong>Full resync</strong> after switching calendars.
              </li>
            </ul>
          </div>
        </li>
      </ol>
    </section>
  );
}
