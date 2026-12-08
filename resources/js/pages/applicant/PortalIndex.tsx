import { Head, Link } from '@inertiajs/react';
import { ApplicantLayout } from '@/layouts/Layouts';
import { Badge, Card } from '@/components/ui';

interface PortalApp {
    id: string;
    reference: string;
    applicantName: string;
    status: string;
    statusLabel: string;
    submittedAt?: string | null;
}

export default function PortalIndex({ applications }: { applications: PortalApp[] }) {
    return (
        <ApplicantLayout>
            <Head title="Your applications" />
            <div className="space-y-6">
                <div>
                    <h1 className="text-2xl font-semibold">Your applications</h1>
                    <p className="mt-1 text-sm text-muted-foreground">
                        Only applications linked to your account in this organisation are shown
                        here.
                    </p>
                </div>
                {applications.length === 0 ? (
                    <Card className="space-y-3">
                        <p className="text-sm text-muted-foreground">
                            You have not started an application with this organisation yet.
                        </p>
                        <Link href="/organisations" className="text-sm font-medium text-primary underline">
                            Find an organisation
                        </Link>
                    </Card>
                ) : (
                    <div className="space-y-3">
                        {applications.map((app) => (
                            <Card key={app.id} className="flex flex-wrap items-center justify-between gap-4">
                                <div>
                                    <p className="font-mono text-xs text-muted-foreground">{app.reference}</p>
                                    <h2 className="text-lg font-semibold">{app.applicantName}</h2>
                                </div>
                                <div className="flex items-center gap-3">
                                    <Badge tone="info">{app.statusLabel}</Badge>
                                    <Link
                                        href={`/portal/${app.id}`}
                                        className="rounded-md bg-primary px-3.5 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                                    >
                                        Open application
                                    </Link>
                                </div>
                            </Card>
                        ))}
                    </div>
                )}
            </div>
        </ApplicantLayout>
    );
}
