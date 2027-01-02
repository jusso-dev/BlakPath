import { useEffect } from 'react';
import { EmailCopyToggle } from '@/components/notifications/email-copy-toggle';
import { NotificationList } from '@/components/notifications/notification-list';

export function NotificationsPage() {
  useEffect(() => {
    document.title = 'Notifications — BlakPath';
  }, []);

  return (
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <h1 className="text-2xl font-semibold tracking-tight">Notifications</h1>
      <p className="text-muted-foreground mt-2">
        Updates about work in your current organisation.
      </p>
      <EmailCopyToggle />
      <div className="border-border bg-surface mt-6 rounded-lg border p-4 sm:p-5">
        <NotificationList />
      </div>
    </div>
  );
}

export default NotificationsPage;
