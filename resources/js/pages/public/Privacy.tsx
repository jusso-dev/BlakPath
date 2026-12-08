import { Head, Link } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

export default function Privacy() {
    return (
        <PublicLayout>
            <Head title="Privacy" />
            <Card className="mx-auto max-w-3xl space-y-4">
                <h1 className="text-2xl font-semibold">Privacy &amp; data sovereignty</h1>
                <p className="text-sm text-muted-foreground">
                    BlakPath holds sensitive personal and family records solely on behalf of each
                    participating Aboriginal or Torres Strait Islander organisation in Australian
                    regions (ap-southeast-2). Sensitive fields are sealed at rest, audit logs never
                    store personal free text, and applicants only see records shared directly with
                    them.
                </p>
                <p className="text-sm">
                    Learn how organisation encryption keys protect records on our{' '}
                    <Link href="/key-custody" className="font-medium text-primary underline">
                        key custody overview
                    </Link>
                    .
                </p>
            </Card>
        </PublicLayout>
    );
}
