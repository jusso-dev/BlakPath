import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert, Button, Input } from '@/components/ui';

interface JoinInvite {
    email: string;
    organisationName: string;
    roleName: string;
    emailMatchesSignedIn: boolean;
}

export default function JoinInvitation({
    token,
    invitation,
    signedIn,
}: {
    token: string;
    invitation: JoinInvite | null;
    signedIn: boolean;
}) {
    const form = useForm({ name: '', password: '' });
    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post(`/join/${encodeURIComponent(token)}`);
    };

    return (
        <AuthLayout>
            <Head title="Join organisation" />
            {!invitation ? (
                <div className="space-y-3">
                    <h1 className="text-xl font-semibold">Invitation unavailable</h1>
                    <p className="text-sm text-muted-foreground">
                        This invitation link is invalid, revoked, or has expired.
                    </p>
                    <Link href="/sign-in" className="text-sm font-medium text-primary underline">
                        Back to sign in
                    </Link>
                </div>
            ) : (
                <div className="space-y-5">
                    <div className="space-y-1">
                        <h1 className="text-xl font-semibold">
                            Join {invitation.organisationName}
                        </h1>
                        <p className="text-sm text-muted-foreground">
                            Invited as <strong>{invitation.roleName}</strong> for{' '}
                            <span className="font-mono">{invitation.email}</span>.
                        </p>
                    </div>

                    {signedIn && !invitation.emailMatchesSignedIn ? (
                        <Alert tone="destructive">
                            You are currently signed in with a different email address. Please sign
                            out and sign in as {invitation.email}.
                        </Alert>
                    ) : (
                        <form onSubmit={submit} className="space-y-4">
                            {!signedIn && (
                                <>
                                    <div>
                                        <label htmlFor="name" className="mb-1 block text-sm font-medium">
                                            Full name
                                        </label>
                                        <Input
                                            id="name"
                                            required
                                            value={form.data.name}
                                            onChange={(e) => form.setData('name', e.target.value)}
                                        />
                                    </div>
                                    <div>
                                        <label htmlFor="password" className="mb-1 block text-sm font-medium">
                                            Create password (12+ characters)
                                        </label>
                                        <Input
                                            id="password"
                                            type="password"
                                            minLength={12}
                                            required
                                            value={form.data.password}
                                            onChange={(e) => form.setData('password', e.target.value)}
                                        />
                                    </div>
                                </>
                            )}
                            <Button type="submit" className="w-full" disabled={form.processing}>
                                Accept invitation
                            </Button>
                        </form>
                    )}
                </div>
            )}
        </AuthLayout>
    );
}
