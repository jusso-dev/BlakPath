import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card } from '@/components/ui';

export default function Notifications({
    emailNotifications,
    notifications,
}: {
    emailNotifications: boolean;
    notifications: { id: string; title: string; body?: string | null; readAt?: string | null; createdAt?: string | null }[];
}) {
    return (
        <StaffLayout>
            <Head title="Notifications" />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <h1 className="text-2xl font-semibold">Notifications</h1>
                    <div className="flex gap-2">
                        <Button
                            variant="outline"
                            onClick={() =>
                                router.patch('/notifications/email', {
                                    email_notifications: !emailNotifications,
                                })
                            }
                        >
                            Email copies: {emailNotifications ? 'On' : 'Off'}
                        </Button>
                        <Button variant="secondary" onClick={() => router.post('/notifications/read-all')}>
                            Mark all read
                        </Button>
                    </div>
                </div>

                <Card className="divide-y divide-border">
                    {notifications.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No notifications yet.</p>
                    ) : (
                        notifications.map((n) => (
                            <div key={n.id} className="flex items-start justify-between gap-3 py-3 text-sm">
                                <div>
                                    <p className="font-medium">{n.title}</p>
                                    {n.body && <p className="text-xs text-muted-foreground">{n.body}</p>}
                                </div>
                                <Badge tone={n.readAt ? 'neutral' : 'info'}>
                                    {n.readAt ? 'Read' : 'Unread'}
                                </Badge>
                            </div>
                        ))
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
