import { Head, Link } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Alert, Card } from '@/components/ui';

interface PublicOrg {
    id: string;
    legalName: string;
    displayName: string;
    slug: string;
    organisationType?: string | null;
    abn?: string | null;
}

export default function Organisations({ organisations }: { organisations: PublicOrg[] }) {
    return (
        <PublicLayout>
            <Head title="Find an organisation" />
            <div className="mx-auto max-w-4xl space-y-6">
                <div className="space-y-2">
                    <h1 className="text-3xl font-semibold">Find an organisation</h1>
                    <p className="text-sm text-muted-foreground">
                        Organisations listed below have opted to accept online Confirmation of
                        Aboriginality applications through BlakPath. The list is alphabetical and
                        is not a recommendation.
                    </p>
                </div>
                {organisations.length === 0 ? (
                    <Alert tone="info">No organisations are currently accepting online applications.</Alert>
                ) : (
                    <div className="grid gap-4">
                        {organisations.map((org) => (
                            <Card key={org.id} className="flex flex-wrap items-center justify-between gap-4">
                                <div>
                                    <h2 className="text-lg font-semibold">{org.legalName}</h2>
                                    <p className="text-sm text-muted-foreground">
                                        {org.organisationType || 'Community organisation'}
                                        {org.abn ? ` · ABN ${org.abn}` : ''}
                                    </p>
                                </div>
                                <Link
                                    href={`/organisations/${org.slug}/apply`}
                                    className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                                >
                                    Start an application with {org.displayName}
                                </Link>
                            </Card>
                        ))}
                    </div>
                )}
            </div>
        </PublicLayout>
    );
}
