import { Head, Link, router, usePage } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert, Button } from '@/components/ui';
import type { SharedPageProps } from '@/types';

export default function VerifyEmail() {
    const { auth } = usePage<SharedPageProps>().props;
    return (
        <AuthLayout>
            <Head title="Verify your email" />
            <div className="space-y-4">
                <h1 className="text-2xl font-semibold">Verify your email address</h1>
                <Alert tone="info">
                    Please verify {auth.user?.email ?? 'your email address'} before continuing into
                    your organisation workspace.
                </Alert>
                <div className="flex flex-wrap gap-3">
                    <Link
                        href="/home"
                        className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                    >
                        Continue to dashboard
                    </Link>
                    <Button variant="outline" onClick={() => router.post('/logout')}>
                        Sign out
                    </Button>
                </div>
            </div>
        </AuthLayout>
    );
}
