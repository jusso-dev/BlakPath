import { Head, Link } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

export default function Support() {
    return (
        <PublicLayout>
            <Head title="Support" />
            <Card className="mx-auto max-w-3xl space-y-4">
                <h1 className="text-2xl font-semibold">Support</h1>
                <p className="text-sm text-muted-foreground">
                    If you are applying for Confirmation of Aboriginality, please contact the
                    community organisation managing your application directly. BlakPath staff cannot
                    make or alter identity decisions.
                </p>
                <div>
                    <Link
                        href="/sign-in"
                        className="inline-flex rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                    >
                        Staff sign in
                    </Link>
                </div>
            </Card>
        </PublicLayout>
    );
}
