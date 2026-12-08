import React, { useState } from 'react';
import { Head, router } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Button, Card, Input } from '@/components/ui';

export default function Verify() {
    const [code, setCode] = useState('');

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        const trimmed = code.trim();
        if (!trimmed) return;
        router.visit(`/verify/${encodeURIComponent(trimmed)}`);
    };

    return (
        <PublicLayout>
            <Head title="Check a certificate" />
            <Card className="mx-auto max-w-xl space-y-5">
                <div className="space-y-1">
                    <h1 className="text-2xl font-semibold">Check a certificate</h1>
                    <p className="text-sm text-muted-foreground">
                        Enter the verification code printed on a BlakPath-sealed Confirmation of
                        Aboriginality certificate to check its authenticity without exposing private
                        case records.
                    </p>
                </div>
                <form onSubmit={submit} className="space-y-4">
                    <div>
                        <label htmlFor="verification_code" className="mb-1 block text-sm font-medium">
                            Verification code
                        </label>
                        <Input
                            id="verification_code"
                            placeholder="e.g. ABCD12-EFGH34-JKLM56-NPQR78"
                            value={code}
                            onChange={(e) => setCode(e.target.value)}
                            required
                        />
                    </div>
                    <Button type="submit">Verify certificate</Button>
                </form>
            </Card>
        </PublicLayout>
    );
}
