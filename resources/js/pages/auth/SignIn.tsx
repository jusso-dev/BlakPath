import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert, Button, Input } from '@/components/ui';

export default function SignIn({ returnTo }: { returnTo?: string | null }) {
    const form = useForm({
        email: '',
        password: '',
        remember: false,
        return_to: returnTo ?? '',
    });

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/sign-in');
    };

    return (
        <AuthLayout>
            <Head title="Sign in" />
            <div className="space-y-5">
                <div className="space-y-1">
                    <h1 className="text-2xl font-semibold">Sign in to BlakPath</h1>
                    <p className="text-sm text-muted-foreground">
                        Access your community organisation workspace or applicant portal.
                    </p>
                </div>

                <form onSubmit={submit} className="space-y-4">
                    <div>
                        <label htmlFor="email" className="mb-1 block text-sm font-medium">
                            Email address
                        </label>
                        <Input
                            id="email"
                            type="email"
                            autoComplete="email"
                            required
                            value={form.data.email}
                            onChange={(e) => form.setData('email', e.target.value)}
                        />
                        {form.errors.email && (
                            <p className="mt-1 text-xs text-destructive">{form.errors.email}</p>
                        )}
                    </div>
                    <div>
                        <div className="mb-1 flex items-center justify-between">
                            <label htmlFor="password" className="text-sm font-medium">
                                Password
                            </label>
                            <Link href="/forgot-password" className="text-xs text-primary underline">
                                Forgot password?
                            </Link>
                        </div>
                        <Input
                            id="password"
                            type="password"
                            autoComplete="current-password"
                            required
                            value={form.data.password}
                            onChange={(e) => form.setData('password', e.target.value)}
                        />
                    </div>
                    <label className="flex items-center gap-2 text-sm">
                        <input
                            type="checkbox"
                            checked={form.data.remember}
                            onChange={(e) => form.setData('remember', e.target.checked)}
                        />
                        Remember me
                    </label>
                    <Button type="submit" className="w-full" disabled={form.processing}>
                        Sign in
                    </Button>
                </form>

                <Alert tone="info">
                    BlakPath accounts are invite-only. Contact your organisation administrator if
                    you need staff access.
                </Alert>
            </div>
        </AuthLayout>
    );
}
