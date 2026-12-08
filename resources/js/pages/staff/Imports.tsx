import React from 'react';
import { Head, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Button, Card, Textarea } from '@/components/ui';

export default function Imports() {
    const form = useForm({ csv_text: 'applicant_name,reference\n' });

    return (
        <StaffLayout>
            <Head title="Bulk import applications" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Import existing applications</h1>
                <Card className="space-y-4">
                    <p className="text-sm text-muted-foreground">
                        Paste CSV rows (<code>applicant_name,reference</code>) to create draft
                        application records in your organisation.
                    </p>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/imports');
                        }}
                        className="space-y-3"
                    >
                        <Textarea
                            aria-label="CSV rows"
                            rows={6}
                            required
                            value={form.data.csv_text}
                            onChange={(e) => form.setData('csv_text', e.target.value)}
                        />
                        <Button type="submit" disabled={form.processing}>
                            Import as drafts
                        </Button>
                    </form>
                </Card>
            </div>
        </StaffLayout>
    );
}
