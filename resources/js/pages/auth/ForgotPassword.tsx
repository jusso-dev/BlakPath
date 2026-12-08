import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Button, Input } from '@/components/ui';

export default function ForgotPassword() {
    const form = useForm({ email: '' });
    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/forgot-password');
    };
    return (
        <AuthLayout>
            <Head title="Forgot password" />
            <div className="space-y-4">
                <h1 className="text-2xl font-semibold">Reset your password</h1>
                <p className="text-sm text-muted-foreground">
                    Enter your email address and we will send reset instructions if an account
                    exists.
                </p>
                <form onSubmit={submit} className="space-y-4">
                    <div>
                        <label htmlFor="email" className="mb-1 block text-sm font-medium">
                            Email address
                        </label>
                        <Input
                            id="email"
                            type="email"
                            required
                            value={form.data.email}
                            onChange={(e) => form.setData('email', e.target.value)}
                        />
                    </div>
                    <Button type="submit" className="w-full" disabled={form.processing}>
                        Send reset link
                    </Button>
                </form>
                <Link href="/sign-in" className="inline-block text-sm text-primary underline">
                    Back to sign in
                </Link>
            </div>
        </AuthLayout>
    );
}
