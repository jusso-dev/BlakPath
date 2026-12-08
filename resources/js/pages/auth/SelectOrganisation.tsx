import { Head, router } from '@inertiajs/react';
import { AuthLayout } from '@/layouts/Layouts';
import { Alert, Button } from '@/components/ui';
import type { SharedOrgOption } from '@/types';

export default function SelectOrganisation({
    organisations,
}: {
    organisations: SharedOrgOption[];
}) {
    const choose = (orgId: string) => {
        router.post('/select-organisation', { organisation_id: orgId });
    };

    return (
        <AuthLayout>
            <Head title="Choose an organisation" />
            <div className="space-y-5">
                <div>
                    <h1 className="text-2xl font-semibold">Choose an organisation</h1>
                    <p className="mt-1 text-sm text-muted-foreground">
                        Select which community organisation workspace you are working in now.
                    </p>
                </div>

                {organisations.length === 0 ? (
                    <Alert tone="warning">
                        Your account does not currently have an active organisation membership.
                    </Alert>
                ) : (
                    <div className="space-y-3">
                        {organisations.map((org) => (
                            <div
                                key={org.id}
                                className="flex items-center justify-between gap-3 rounded-lg border border-border p-4"
                            >
                                <div>
                                    <p className="font-semibold">{org.legalName}</p>
                                    <p className="text-xs text-muted-foreground">
                                        {org.roles.join(', ')}
                                    </p>
                                </div>
                                <Button onClick={() => choose(org.id)}>Open</Button>
                            </div>
                        ))}
                    </div>
                )}

                <Button variant="ghost" onClick={() => router.post('/logout')}>
                    Sign out
                </Button>
            </div>
        </AuthLayout>
    );
}
