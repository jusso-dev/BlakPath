import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Alert, Button, Card, Input, Textarea } from '@/components/ui';

interface OrgProp {
    id: string;
    legalName: string;
    displayName: string;
    slug: string;
    abn?: string | null;
}

export default function Apply({
    slug,
    organisation,
    signedIn,
}: {
    slug: string;
    organisation: OrgProp | null;
    signedIn: boolean;
}) {
    const form = useForm({
        applicant_name: '',
        community_connection: '',
        contact_phone: '',
    });

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post(`/organisations/${slug}/apply`);
    };

    return (
        <PublicLayout>
            <Head title="Start an application" />
            <div className="mx-auto max-w-2xl space-y-6">
                {!organisation ? (
                    <Card className="space-y-4">
                        <h1 className="text-2xl font-semibold">Applications are not open</h1>
                        <p className="text-sm text-muted-foreground">
                            This organisation is not currently accepting online applications through
                            BlakPath, or the link is no longer active.
                        </p>
                        <Link href="/organisations" className="text-sm font-medium text-primary underline">
                            View organisations accepting applications
                        </Link>
                    </Card>
                ) : !signedIn ? (
                    <Card className="space-y-4">
                        <h1 className="text-2xl font-semibold">
                            Apply with {organisation.legalName}
                        </h1>
                        <p className="text-sm text-muted-foreground">
                            Sign in to start your Confirmation of Aboriginality application securely
                            with {organisation.displayName}.
                        </p>
                        <Link
                            href={`/sign-in?returnTo=${encodeURIComponent(`/organisations/${slug}/apply`)}`}
                            className="inline-flex rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                        >
                            Sign in to start
                        </Link>
                    </Card>
                ) : (
                    <Card className="space-y-6">
                        <div>
                            <h1 className="text-2xl font-semibold">
                                Start an application with {organisation.legalName}
                            </h1>
                            <p className="mt-1 text-sm text-muted-foreground">
                                Your details will only be visible to authorised staff inside{' '}
                                {organisation.displayName}.
                            </p>
                        </div>
                        <Alert tone="info">
                            BlakPath records your application and supporting documents. Authorised
                            community representatives consider and decide every application.
                        </Alert>
                        <form onSubmit={submit} className="space-y-4">
                            <div>
                                <label htmlFor="applicant_name" className="mb-1 block text-sm font-medium">
                                    Full name
                                </label>
                                <Input
                                    id="applicant_name"
                                    required
                                    value={form.data.applicant_name}
                                    onChange={(e) => form.setData('applicant_name', e.target.value)}
                                />
                            </div>
                            <div>
                                <label htmlFor="contact_phone" className="mb-1 block text-sm font-medium">
                                    Contact phone (optional)
                                </label>
                                <Input
                                    id="contact_phone"
                                    value={form.data.contact_phone}
                                    onChange={(e) => form.setData('contact_phone', e.target.value)}
                                />
                            </div>
                            <div>
                                <label htmlFor="community_connection" className="mb-1 block text-sm font-medium">
                                    Community / mob connection
                                </label>
                                <Textarea
                                    id="community_connection"
                                    rows={4}
                                    value={form.data.community_connection}
                                    onChange={(e) => form.setData('community_connection', e.target.value)}
                                />
                            </div>
                            <Button type="submit" disabled={form.processing}>
                                Submit application
                            </Button>
                        </form>
                    </Card>
                )}
            </div>
        </PublicLayout>
    );
}
