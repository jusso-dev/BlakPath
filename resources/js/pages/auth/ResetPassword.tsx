import { Head, Link } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert } from '@/components/ui';

export default function ResetPassword({ token }: { token?: string | null }) {
    return (
        <AuthLayout>
            <Head title="Reset password" />
            <div className="space-y-4">
                <h1 className="text-2xl font-semibold">Set a new password</h1>
                {!token ? (
                    <Alert tone="destructive">This password reset link is missing or invalid.</Alert>
                ) : (
                    <Alert tone="info">
                        Contact your organisation administrator if you require a fresh password
                        reset link.
                    </Alert>
                )}
                <Link href="/sign-in" className="inline-block text-sm text-primary underline">
                    Back to sign in
                </Link>
            </div>
        </AuthLayout>
    );
}
