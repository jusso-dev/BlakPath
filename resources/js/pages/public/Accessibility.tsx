import { Head } from '@inertiajs/react';
import { PublicLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

export default function Accessibility() {
    return (
        <PublicLayout>
            <Head title="Accessibility" />
            <Card className="mx-auto max-w-3xl space-y-4">
                <h1 className="text-2xl font-semibold">Accessibility statement</h1>
                <p className="text-sm text-muted-foreground">
                    BlakPath is designed to meet WCAG 2.2 Level AA across public, applicant, and
                    staff journeys. All workflows support keyboard navigation, visible high-contrast
                    focus rings, screen-reader labels, reduced motion preferences, and status
                    indicators that pair icons with plain Australian English text.
                </p>
            </Card>
        </PublicLayout>
    );
}
