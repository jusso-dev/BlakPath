import React from 'react';
import { Head, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input } from '@/components/ui';

export default function SettingsSso({
    providers,
}: {
    providers: { id: string; providerKey: string; issuer: string; clientId: string; domain: string; enabled: boolean }[];
}) {
    const form = useForm({
        provider_key: 'entra',
        issuer: '',
        client_id: '',
        domain: '',
    });

    return (
        <StaffLayout>
            <Head title="Single sign-on" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Single sign-on (OIDC / Entra)</h1>
                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Configure identity provider</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/settings/sso', { onSuccess: () => form.reset('issuer', 'client_id', 'domain') });
                        }}
                        className="grid gap-3 md:grid-cols-2"
                    >
                        <Input
                            placeholder="Provider key (e.g. entra)"
                            required
                            value={form.data.provider_key}
                            onChange={(e) => form.setData('provider_key', e.target.value)}
                        />
                        <Input
                            placeholder="Verified email domain (e.g. council.org.au)"
                            required
                            value={form.data.domain}
                            onChange={(e) => form.setData('domain', e.target.value)}
                        />
                        <Input
                            type="url"
                            placeholder="OIDC Issuer URL"
                            required
                            value={form.data.issuer}
                            onChange={(e) => form.setData('issuer', e.target.value)}
                        />
                        <Input
                            placeholder="Client ID"
                            required
                            value={form.data.client_id}
                            onChange={(e) => form.setData('client_id', e.target.value)}
                        />
                        <div className="md:col-span-2">
                            <Button type="submit">Save SSO provider</Button>
                        </div>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {providers.map((p) => (
                        <div key={p.id} className="flex items-center justify-between py-3 text-sm">
                            <div>
                                <p className="font-semibold">
                                    {p.providerKey} ({p.domain})
                                </p>
                                <p className="font-mono text-xs text-muted-foreground">{p.issuer}</p>
                            </div>
                            <Badge tone={p.enabled ? 'success' : 'neutral'}>
                                {p.enabled ? 'Enabled' : 'Disabled'}
                            </Badge>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
