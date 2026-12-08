import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input } from '@/components/ui';

export default function FormsIndex({
    forms,
}: {
    forms: { id: string; title: string; description?: string | null; status: string; fieldCount: number }[];
}) {
    const form = useForm({ title: '', description: '' });

    return (
        <StaffLayout>
            <Head title="Forms" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Intake &amp; information forms</h1>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Create a form</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/forms');
                        }}
                        className="grid gap-3 md:grid-cols-3"
                    >
                        <Input
                            aria-label="Form title"
                            placeholder="Form title"
                            required
                            value={form.data.title}
                            onChange={(e) => form.setData('title', e.target.value)}
                        />
                        <Input
                            aria-label="Form description"
                            placeholder="Short description"
                            value={form.data.description}
                            onChange={(e) => form.setData('description', e.target.value)}
                        />
                        <Button type="submit" disabled={form.processing}>
                            Create form
                        </Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {forms.length === 0 ? (
                        <p className="text-sm text-muted-foreground">
                            No forms yet. Create your first intake form above.
                        </p>
                    ) : (
                        forms.map((f) => (
                            <div key={f.id} className="flex flex-wrap items-center justify-between gap-3 py-3">
                                <div>
                                    <Link href={`/forms/${f.id}`} className="font-semibold hover:text-primary">
                                        {f.title}
                                    </Link>
                                    <p className="text-xs text-muted-foreground">
                                        {f.description || 'No description'} · {f.fieldCount} fields
                                    </p>
                                </div>
                                <Badge tone={f.status === 'published' ? 'success' : 'neutral'}>
                                    {f.status}
                                </Badge>
                            </div>
                        ))
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
