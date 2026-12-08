import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input } from '@/components/ui';

export default function SettingsWebhooks({
    endpoints,
    deliveries,
}: {
    endpoints: { id: string; url: string; events: string[]; active: boolean }[];
    deliveries: { id: string; event: string; status: string; attempts: number; lastResponseCode?: number | null }[];
}) {
    const form = useForm({
        url: '',
        events: ['decision.finalised', 'certificate.signed', 'certificate.revoked'],
    });

    return (
        <StaffLayout>
            <Head title="Webhooks" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Outbound webhooks</h1>
                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Register webhook endpoint</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/settings/webhooks', { onSuccess: () => form.reset('url') });
                        }}
                        className="flex gap-2"
                    >
                        <Input
                            type="url"
                            placeholder="https://example.org.au/webhooks/blakpath"
                            required
                            value={form.data.url}
                            onChange={(e) => form.setData('url', e.target.value)}
                        />
                        <Button type="submit">Add endpoint</Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {endpoints.map((ep) => (
                        <div key={ep.id} className="flex items-center justify-between py-3 text-sm">
                            <div>
                                <p className="font-mono font-medium">{ep.url}</p>
                                <p className="text-xs text-muted-foreground">{ep.events.join(', ')}</p>
                            </div>
                            <Button
                                variant="outline"
                                onClick={() => router.delete(`/settings/webhooks/${ep.id}`)}
                            >
                                Remove
                            </Button>
                        </div>
                    ))}
                </Card>

                {deliveries.length > 0 && (
                    <Card className="space-y-2 text-xs">
                        <h2 className="text-base font-semibold">Recent deliveries</h2>
                        {deliveries.map((d) => (
                            <div key={d.id} className="flex items-center justify-between">
                                <span className="font-mono">{d.event}</span>
                                <Badge tone={d.status === 'delivered' ? 'success' : 'warning'}>
                                    {d.status} ({d.attempts} attempts)
                                </Badge>
                            </div>
                        ))}
                    </Card>
                )}
            </div>
        </StaffLayout>
    );
}
