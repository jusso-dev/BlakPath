import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Button, Input } from '@/components/ui';

export default function TwoFactor() {
    const form = useForm({ code: '', use_recovery_code: false });
    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/sign-in/two-factor');
    };

    return (
        <AuthLayout>
            <Head title="Two-factor verification" />
            <div className="space-y-5">
                <div>
                    <h1 className="text-2xl font-semibold">Two-factor verification</h1>
                    <p className="mt-1 text-sm text-muted-foreground">
                        Enter the 6-digit code from your authenticator app or switch to a backup
                        recovery code.
                    </p>
                </div>
                <form onSubmit={submit} className="space-y-4">
                    <div>
                        <label htmlFor="code" className="mb-1 block text-sm font-medium">
                            {form.data.use_recovery_code ? 'Backup recovery code' : '6-digit code'}
                        </label>
                        <Input
                            id="code"
                            required
                            autoFocus
                            value={form.data.code}
                            onChange={(e) => form.setData('code', e.target.value)}
                        />
                    </div>
                    <label className="flex items-center gap-2 text-sm">
                        <input
                            type="checkbox"
                            checked={form.data.use_recovery_code}
                            onChange={(e) => form.setData('use_recovery_code', e.target.checked)}
                        />
                        Use a one-time backup code instead
                    </label>
                    <Button type="submit" className="w-full" disabled={form.processing}>
                        Verify and sign in
                    </Button>
                </form>
                <Link href="/sign-in" className="inline-block text-sm text-primary underline">
                    Back to sign in
                </Link>
            </div>
        </AuthLayout>
    );
}
