import { Head, Link } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

export default function ErrorPage({ status }: { status?: number }) {
    const code = status ?? 500;
    const title =
        code === 404
            ? 'Page not found'
            : code === 403
              ? 'Access not permitted'
              : 'Something went wrong';
    return (
        <PublicLayout>
            <Head title={title} />
            <Card className="mx-auto max-w-xl space-y-4">
                <p className="font-mono text-sm text-primary">Error {code}</p>
                <h1 className="text-2xl font-semibold">{title}</h1>
                <p className="text-sm text-muted-foreground">
                    {code === 404
                        ? 'The page you requested could not be found.'
                        : code === 403
                          ? 'Your account does not have permission for this page or organisation.'
                          : 'An unexpected error occurred while handling your request.'}
                </p>
                <div className="pt-2">
                    <Link
                        href="/"
                        className="inline-flex rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                    >
                        Return to BlakPath home
                    </Link>
                </div>
            </Card>
        </PublicLayout>
    );
}
