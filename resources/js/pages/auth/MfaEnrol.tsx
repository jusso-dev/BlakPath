import React, { useState } from 'react';
import { Head, Link, router, useForm } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Input } from '@/components/ui';

interface PasskeyItem {
    id: string;
    name: string;
    deviceType?: string | null;
    createdAt?: string | null;
}

export default function MfaEnrol({
    totpEnabled,
    passkeys,
}: {
    totpEnabled: boolean;
    passkeys: PasskeyItem[];
}) {
    const passkeyForm = useForm({ name: '' });
    const [totpPassword, setTotpPassword] = useState('');
    const [totpError, setTotpError] = useState<string | null>(null);
    const [totpSetup, setTotpSetup] = useState<{
        secret: string;
        recoveryCodes: string[];
    } | null>(null);
    const confirmForm = useForm({ code: '' });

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
            setTotpError(data.error ?? 'Could not begin two-factor setup.');
            return;
        }
        setTotpSetup({
            secret: data.secret ?? '',
            recoveryCodes: data.recoveryCodes ?? [],
        });
    };

    const hasFactor = totpEnabled || passkeys.length > 0;

    return (
        <AuthLayout>
            <Head title="Enrol a second factor" />
            <div className="space-y-6">
                <div>
                    <h1 className="text-2xl font-semibold">Enrol a second factor</h1>
                    <p className="mt-1 text-sm text-muted-foreground">
                        Organisation staff must enrol a security key or authenticator app before
                        accessing case records.
                    </p>
                </div>

                {hasFactor && (
                    <Alert tone="success">
                        Second factor enrolled.{' '}
                        <Link href="/home" className="font-semibold underline">
                            Continue to your workspace
                        </Link>
                    </Alert>
                )}

                <div className="space-y-3 border-t border-border pt-4">
                    <div className="flex items-center justify-between">
                        <h2 className="text-base font-semibold">Security keys / passkeys</h2>
                        <Badge tone={passkeys.length > 0 ? 'success' : 'warning'}>
                            {passkeys.length} enrolled
                        </Badge>
                    </div>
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
                            aria-label="Security key name"
                            placeholder="e.g. Office MacBook Touch ID"
                            required
                            value={passkeyForm.data.name}
                            onChange={(e) => passkeyForm.setData('name', e.target.value)}
                        />
                        <Button type="submit" disabled={passkeyForm.processing}>
                            Add key
                        </Button>
                    </form>
                </div>

                <div className="space-y-3 border-t border-border pt-4">
                    <div className="flex items-center justify-between">
                        <h2 className="text-base font-semibold">Authenticator app (TOTP)</h2>
                        <Badge tone={totpEnabled ? 'success' : 'neutral'}>
                            {totpEnabled ? 'Enabled' : 'Not enabled'}
                        </Badge>
                    </div>
                    {totpError && <Alert tone="destructive">{totpError}</Alert>}
                    {!totpSetup ? (
                        <form onSubmit={startTotp} className="space-y-2">
                            <Input
                                type="password"
                                aria-label="Current password to start authenticator setup"
                                placeholder="Confirm current password"
                                required
                                value={totpPassword}
                                onChange={(e) => setTotpPassword(e.target.value)}
                            />
                            <Button type="submit" variant="outline">
                                Set up authenticator app
                            </Button>
                        </form>
                    ) : (
                        <div className="space-y-3 rounded-lg bg-surface-muted p-4 text-sm">
                            <p>
                                Manual setup key:{' '}
                                <code className="font-mono font-semibold">{totpSetup.secret}</code>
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
                                    placeholder="Enter 6-digit code"
                                    required
                                    value={confirmForm.data.code}
                                    onChange={(e) => confirmForm.setData('code', e.target.value)}
                                />
                                <Button type="submit">Confirm</Button>
                            </form>
                        </div>
                    )}
                </div>
            </div>
        </AuthLayout>
    );
}
