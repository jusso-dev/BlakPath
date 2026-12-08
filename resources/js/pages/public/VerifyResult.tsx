import React, { useState } from 'react';
import { Head, Link } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input } from '@/components/ui';

interface Verification {
    state: 'valid' | 'superseded' | 'revoked' | 'not_valid' | 'not_found';
    code: string;
    reference?: string;
    organisationName?: string;
    status?: string;
    signedAt?: string | null;
    revokedAt?: string | null;
    sealValid?: boolean;
    signingKeyId?: string | null;
    hasHolderBinding?: boolean;
}

export default function VerifyResult({ verification }: { verification: Verification }) {
    const [holderName, setHolderName] = useState('');
    const [checkResult, setCheckResult] = useState<string | null>(null);
    const [checking, setChecking] = useState(false);

    const checkHolder = async (e: React.FormEvent) => {
        e.preventDefault();
        setChecking(true);
        try {
            const res = await fetch(`/api/public/verify/${encodeURIComponent(verification.code)}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                body: JSON.stringify({ holder_name: holderName }),
            });
            const data = (await res.json()) as { result?: string };
            setCheckResult(data.result ?? 'error');
        } finally {
            setChecking(false);
        }
    };

    return (
        <PublicLayout>
            <Head title="Certificate verification result" />
            <div className="mx-auto max-w-2xl space-y-6">
                <Card className="space-y-5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <h1 className="text-2xl font-semibold">Certificate verification</h1>
                        {verification.state === 'valid' && <Badge tone="success">Valid &amp; sealed</Badge>}
                        {verification.state === 'revoked' && <Badge tone="destructive">Revoked</Badge>}
                        {verification.state === 'superseded' && <Badge tone="warning">Superseded</Badge>}
                        {(verification.state === 'not_found' || verification.state === 'not_valid') && (
                            <Badge tone="destructive">Not valid</Badge>
                        )}
                    </div>

                    {verification.state === 'not_found' ? (
                        <Alert tone="destructive" title="Certificate not found">
                            No certificate matches code <span className="font-mono">{verification.code}</span>.
                        </Alert>
                    ) : (
                        <>
                            <dl className="grid grid-cols-1 gap-3 rounded-lg bg-surface-muted p-4 text-sm sm:grid-cols-2">
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Reference</dt>
                                    <dd className="font-mono font-medium">{verification.reference}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Organisation</dt>
                                    <dd className="font-medium">{verification.organisationName}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Status</dt>
                                    <dd className="capitalize">{verification.status}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Signed on</dt>
                                    <dd>{verification.signedAt || 'Not signed'}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Digital seal</dt>
                                    <dd>{verification.sealValid ? 'Verified intact' : 'Not verified'}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs uppercase text-muted-foreground">Signing key</dt>
                                    <dd className="font-mono text-xs">{verification.signingKeyId || '—'}</dd>
                                </div>
                            </dl>

                            {verification.hasHolderBinding && verification.state === 'valid' && (
                                <form onSubmit={checkHolder} className="space-y-3 border-t border-border pt-4">
                                    <h2 className="text-base font-semibold">Check printed holder name</h2>
                                    <p className="text-xs text-muted-foreground">
                                        Enter the full name printed on the certificate to confirm it
                                        matches the sealed holder binding hash. No personal data is
                                        displayed.
                                    </p>
                                    <div className="flex gap-2">
                                        <Input
                                            aria-label="Printed holder name"
                                            placeholder="Full name as printed on certificate"
                                            value={holderName}
                                            onChange={(e) => setHolderName(e.target.value)}
                                            required
                                        />
                                        <Button type="submit" disabled={checking}>
                                            Check name
                                        </Button>
                                    </div>
                                    {checkResult === 'match' && (
                                        <Alert tone="success">
                                            The entered name matches the sealed certificate holder binding.
                                        </Alert>
                                    )}
                                    {checkResult === 'no_match' && (
                                        <Alert tone="destructive">
                                            The entered name does not match the sealed certificate.
                                        </Alert>
                                    )}
                                </form>
                            )}
                        </>
                    )}

                    <Link href="/verify" className="inline-block text-sm font-medium text-primary underline">
                        Check another certificate
                    </Link>
                </Card>
            </div>
        </PublicLayout>
    );
}
