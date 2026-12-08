import React, { useState } from 'react';
import { Head, Link, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input } from '@/components/ui';

export default function SettingsSecurity({
    totpEnabled,
    passkeys,
    canConfigure,
    canManagePeople,
    canManageTemplates,
}: {
    totpEnabled: boolean;
    passkeys: { id: string; name: string; createdAt?: string | null }[];
    canConfigure: boolean;
    canManagePeople: boolean;
    canManageTemplates: boolean;
}) {
    const passkeyForm = useForm({ name: '' });
    const [totpPassword, setTotpPassword] = useState('');
    const [totpError, setTotpError] = useState<string | null>(null);
    const [totpSetup, setTotpSetup] = useState<{ secret: string; recoveryCodes: string[] } | null>(
        null,
    );
    const confirmForm = useForm({ code: '' });
    const disableForm = useForm({ current_password: '' });

    const startTotp = async (e: React.FormEvent) => {
        e.preventDefault();
        setTotpError(null);
        const res = await fetch('/account/security/totp/setup', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json',
                Accept: 'application/json',
                'X-XSRF-TOKEN': decodeURIComponent(
                    document.cookie
                        .split('; ')
                        .find((c) => c.startsWith('XSRF-TOKEN='))
                        ?.split('=')[1] ?? '',
                ),
            },
            body: JSON.stringify({ current_password: totpPassword }),
        });
        const data = (await res.json()) as {
            secret?: string;
            recoveryCodes?: string[];
            error?: string;
        };
        if (!res.ok) {
            setTotpError(data.error ?? 'Current password did not match.');
            return;
        }
        setTotpSetup({
            secret: data.secret ?? '',
            recoveryCodes: data.recoveryCodes ?? [],
        });
    };

    return (
        <StaffLayout>
            <Head title="Account security & settings" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Account security &amp; organisation settings</h1>

                <nav aria-label="Settings sections" className="flex flex-wrap gap-2 text-sm">
                    {canManagePeople && (
                        <Link href="/settings/people" className="rounded-md border border-border-strong bg-surface px-3 py-1.5 hover:bg-surface-muted">
                            People &amp; invitations
                        </Link>
                    )}
                    {canConfigure && (
                        <>
                            <Link href="/settings/organisation" className="rounded-md border border-border-strong bg-surface px-3 py-1.5 hover:bg-surface-muted">
                                Organisation
                            </Link>
                            <Link href="/settings/encryption-keys" className="rounded-md border border-border-strong bg-surface px-3 py-1.5 hover:bg-surface-muted">
                                Encryption keys
                            </Link>
                            <Link href="/settings/certificate" className="rounded-md border border-border-strong bg-surface px-3 py-1.5 hover:bg-surface-muted">
                                Certificate template
                            </Link>
                        </>
                    )}
                    {canManageTemplates && (
                        <Link href="/settings/correspondence" className="rounded-md border border-border-strong bg-surface px-3 py-1.5 hover:bg-surface-muted">
                            Letter templates
                        </Link>
                    )}
                </nav>

                <Card className="space-y-4">
                    <div className="flex items-center justify-between">
                        <h2 className="text-lg font-semibold">Security keys / passkeys</h2>
                        <Badge tone={passkeys.length > 0 ? 'success' : 'warning'}>
                            {passkeys.length} enrolled
                        </Badge>
                    </div>
                    <div className="space-y-2">
                        {passkeys.map((pk) => (
                            <div key={pk.id} className="flex items-center justify-between rounded border border-border px-3 py-2 text-sm">
                                <span>{pk.name}</span>
                                <Button
                                    variant="ghost"
                                    onClick={() => router.delete(`/account/security/passkeys/${pk.id}`)}
                                >
                                    Remove
                                </Button>
                            </div>
                        ))}
                    </div>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            passkeyForm.post('/account/security/passkeys', {
                                onSuccess: () => passkeyForm.reset(),
                            });
                        }}
                        className="flex gap-2"
                    >
                        <Input
                            placeholder="New security key name"
                            required
                            value={passkeyForm.data.name}
                            onChange={(e) => passkeyForm.setData('name', e.target.value)}
                        />
                        <Button type="submit">Add passkey</Button>
                    </form>
                </Card>

                <Card className="space-y-4">
                    <div className="flex items-center justify-between">
                        <h2 className="text-lg font-semibold">Authenticator app (TOTP)</h2>
                        <Badge tone={totpEnabled ? 'success' : 'neutral'}>
                            {totpEnabled ? 'Enabled' : 'Disabled'}
                        </Badge>
                    </div>
                    {totpError && <Alert tone="destructive">{totpError}</Alert>}
                    {totpEnabled ? (
                        <form
                            onSubmit={(e) => {
                                e.preventDefault();
                                disableForm.post('/account/security/totp/disable');
                            }}
                            className="flex gap-2"
                        >
                            <Input
                                type="password"
                                placeholder="Current password to disable TOTP"
                                required
                                value={disableForm.data.current_password}
                                onChange={(e) => disableForm.setData('current_password', e.target.value)}
                            />
                            <Button type="submit" variant="destructive">
                                Disable TOTP
                            </Button>
                        </form>
                    ) : !totpSetup ? (
                        <form onSubmit={startTotp} className="flex gap-2">
                            <Input
                                type="password"
                                placeholder="Current password"
                                required
                                value={totpPassword}
                                onChange={(e) => setTotpPassword(e.target.value)}
                            />
                            <Button type="submit" variant="outline">
                                Enable authenticator app
                            </Button>
                        </form>
                    ) : (
                        <div className="space-y-3 rounded-lg bg-surface-muted p-4 text-sm">
                            <p>
                                Secret: <code className="font-mono font-semibold">{totpSetup.secret}</code>
                            </p>
                            <p className="text-xs text-muted-foreground">
                                Backup codes: {totpSetup.recoveryCodes.join(', ')}
                            </p>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    confirmForm.post('/account/security/totp/confirm');
                                }}
                                className="flex gap-2"
                            >
                                <Input
                                    placeholder="6-digit code"
                                    required
                                    value={confirmForm.data.code}
                                    onChange={(e) => confirmForm.setData('code', e.target.value)}
                                />
                                <Button type="submit">Confirm</Button>
                            </form>
                        </div>
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
