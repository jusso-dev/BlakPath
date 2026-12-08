import { Head } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Alert, Card } from '@/components/ui';

export default function KeyCustody() {
    return (
        <PublicLayout>
            <Head title="Key custody" />
            <div className="mx-auto max-w-3xl space-y-6">
                <Alert tone="info" title="Community-controlled encryption">
                    Organisations can choose BlakPath-managed keys, organisation-held KMS keys, or
                    escrowed custody so community authorities retain control over data access.
                </Alert>
                <Card className="space-y-4">
                    <h1 className="text-2xl font-semibold">How organisation keys protect records</h1>
                    <p className="text-sm text-muted-foreground">
                        Every organisation receives an isolated encryption context. If a community
                        organisation revokes or disables its key, BlakPath fails closed and blocks
                        record decryption immediately.
                    </p>
                </Card>
            </div>
        </PublicLayout>
    );
}
