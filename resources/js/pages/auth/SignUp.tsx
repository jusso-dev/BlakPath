import { Head, Link } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert } from '@/components/ui';

export default function SignUp() {
    return (
        <AuthLayout>
            <Head title="Invite-only access" />
            <div className="space-y-4">
                <h1 className="text-2xl font-semibold">BlakPath is invite-only</h1>
                <Alert tone="info">
                    Self-registration is disabled to protect community-controlled governance.
                    Ask your organisation administrator for an invitation link.
                </Alert>
                <Link href="/sign-in" className="inline-block text-sm font-medium text-primary underline">
                    Back to sign in
                </Link>
            </div>
        </AuthLayout>
    );
}
