import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { Wordmark } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select, Textarea } from '@/components/ui';

export default function OperatorBreakGlass({
    organisations,
    grants,
}: {
    organisations: { id: string; legalName: string; slug: string }[];
    grants: {
        id: string;
        organisationId: string;
        supportCaseRef: string;
        purpose: string;
        scope: string;
        status: string;
        durationMinutes: number;
    }[];
}) {
    const form = useForm({
        organisation_id: organisations[0]?.id ?? '',
        support_case_ref: '',
        purpose: '',
        scope: 'applications:read',
        duration_minutes: 60,
    });

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/operator/break-glass', { onSuccess: () => form.reset('support_case_ref', 'purpose') });
    };

    return (
        <div className="min-h-screen bg-background">
            <Head title="Operator break-glass" />
            <header className="border-b border-border bg-surface">
                <div className="mx-auto flex max-w-3xl items-center justify-between px-4 py-4">
                    <div className="flex items-center gap-2">
                        <Wordmark />
                        <span className="text-xs font-semibold uppercase text-muted-foreground">Operator</span>
                    </div>
                    <Button variant="ghost" onClick={() => router.post('/logout')}>
                        Sign out
                    </Button>
                </div>
            </header>
            <main id="main-content" className="mx-auto max-w-3xl space-y-6 px-4 py-8">
                <h1 className="text-2xl font-semibold">Emergency read-only break-glass access</h1>
                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Request emergency access</h2>
                    <form onSubmit={submit} className="space-y-3">
                        <Select
                            aria-label="Organisation"
                            value={form.data.organisation_id}
                            onChange={(e) => form.setData('organisation_id', e.target.value)}
                        >
                            {organisations.map((o) => (
                                <option key={o.id} value={o.id}>
                                    {o.legalName} ({o.slug})
                                </option>
                            ))}
                        </Select>
                        <Input
                            placeholder="Support case reference (e.g. SUP-2026-101)"
                            required
                            value={form.data.support_case_ref}
                            onChange={(e) => form.setData('support_case_ref', e.target.value)}
                        />
                        <Textarea
                            placeholder="Specific operational reason for read-only emergency access"
                            required
                            value={form.data.purpose}
                            onChange={(e) => form.setData('purpose', e.target.value)}
                        />
                        <Button type="submit" disabled={form.processing}>
                            Submit break-glass request
                        </Button>
                    </form>
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Your requests</h2>
                    {grants.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No requests submitted.</p>
                    ) : (
                        <div className="space-y-2">
                            {grants.map((g) => (
                                <div key={g.id} className="flex items-center justify-between rounded border border-border p-3 text-sm">
                                    <div>
                                        <p className="font-mono font-medium">{g.supportCaseRef}</p>
                                        <p className="text-xs text-muted-foreground">{g.purpose}</p>
                                    </div>
                                    <Badge tone={g.status === 'approved' ? 'success' : 'warning'}>
                                        {g.status}
                                    </Badge>
                                </div>
                            ))}
                        </div>
                    )}
                </Card>
            </main>
        </div>
    );
}
