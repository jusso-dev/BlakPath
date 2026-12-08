import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input } from '@/components/ui';

export default function SettingsApiKeys({
    revealedKey,
    keys,
}: {
    revealedKey?: string | null;
    keys: { id: string; name: string; prefix: string; scopes: string[]; revokedAt?: string | null }[];
}) {
    const form = useForm({ name: '', scopes: ['applications:read'], purpose: '' });

    return (
        <StaffLayout>
            <Head title="API keys" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Scoped API keys</h1>
                {revealedKey && (
                    <Alert tone="warning" title="Copy your new API key now">
                        <code className="break-all font-mono text-xs">{revealedKey}</code>
                    </Alert>
                )}
                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Create API key</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/settings/api-keys', { onSuccess: () => form.reset('name', 'purpose') });
                        }}
                        className="grid gap-3 md:grid-cols-3"
                    >
                        <Input
                            placeholder="Key name"
                            required
                            value={form.data.name}
                            onChange={(e) => form.setData('name', e.target.value)}
                        />
                        <Input
                            placeholder="Purpose (optional)"
                            value={form.data.purpose}
                            onChange={(e) => form.setData('purpose', e.target.value)}
                        />
                        <Button type="submit">Create scoped key</Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {keys.map((k) => (
                        <div key={k.id} className="flex items-center justify-between py-3 text-sm">
                            <div>
                                <p className="font-semibold">{k.name}</p>
                                <p className="font-mono text-xs text-muted-foreground">
                                    {k.prefix}… · {k.scopes.join(', ')}
                                </p>
                            </div>
                            <div className="flex items-center gap-2">
                                <Badge tone={k.revokedAt ? 'destructive' : 'success'}>
                                    {k.revokedAt ? 'Revoked' : 'Active'}
                                </Badge>
                                {!k.revokedAt && (
                                    <Button
                                        variant="outline"
                                        onClick={() => router.delete(`/settings/api-keys/${k.id}`)}
                                    >
                                        Revoke
                                    </Button>
                                )}
                            </div>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
