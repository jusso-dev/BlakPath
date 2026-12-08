import React, { useState } from 'react';
import { Head, Link, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

interface AppRow {
    id: string;
    reference: string;
    applicantName: string;
    status: string;
    statusLabel: string;
    priority: string;
    assigneeName?: string | null;
}

export default function ApplicationsIndex({
    applications,
    clients,
    filters,
    canCreate,
}: {
    applications: AppRow[];
    clients: { id: string; displayName: string }[];
    filters: { q?: string | null; status?: string | null };
    canCreate: boolean;
}) {
    const [search, setSearch] = useState(filters.q ?? '');
    const [status, setStatus] = useState(filters.status ?? '');
    const createForm = useForm({
        applicant_name: '',
        priority: 'normal',
        client_id: '',
        community_connection: '',
    });

    const applyFilter = (e: React.FormEvent) => {
        e.preventDefault();
        router.get('/applications', { q: search || undefined, status: status || undefined });
    };

    const createApp = (e: React.FormEvent) => {
        e.preventDefault();
        createForm.post('/applications');
    };

    return (
        <StaffLayout>
            <Head title="Applications" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Applications register</h1>

                {canCreate && (
                    <Card className="space-y-4">
                        <h2 className="text-lg font-semibold">Start an application</h2>
                        <form onSubmit={createApp} className="grid gap-3 md:grid-cols-4">
                            <Input
                                aria-label="Applicant full name"
                                placeholder="Applicant full name"
                                required
                                value={createForm.data.applicant_name}
                                onChange={(e) => createForm.setData('applicant_name', e.target.value)}
                            />
                            <Select
                                aria-label="Priority"
                                value={createForm.data.priority}
                                onChange={(e) => createForm.setData('priority', e.target.value)}
                            >
                                <option value="low">Low priority</option>
                                <option value="normal">Normal priority</option>
                                <option value="high">High priority</option>
                            </Select>
                            <Select
                                aria-label="Link client record"
                                value={createForm.data.client_id}
                                onChange={(e) => createForm.setData('client_id', e.target.value)}
                            >
                                <option value="">No linked client</option>
                                {clients.map((c) => (
                                    <option key={c.id} value={c.id}>
                                        {c.displayName}
                                    </option>
                                ))}
                            </Select>
                            <Button type="submit" disabled={createForm.processing}>
                                Create draft
                            </Button>
                        </form>
                    </Card>
                )}

                <Card className="space-y-4">
                    <form onSubmit={applyFilter} className="flex flex-wrap gap-3">
                        <div className="flex-1">
                            <Input
                                aria-label="Search applications by reference or applicant name"
                                placeholder="Search by reference or name (blind-index search)"
                                value={search}
                                onChange={(e) => setSearch(e.target.value)}
                            />
                        </div>
                        <div className="w-48">
                            <Select
                                aria-label="Filter by stage"
                                value={status}
                                onChange={(e) => setStatus(e.target.value)}
                            >
                                <option value="">All stages</option>
                                <option value="draft">Draft</option>
                                <option value="submitted">Submitted</option>
                                <option value="intake_review">Intake review</option>
                                <option value="awaiting_evidence">Awaiting evidence</option>
                                <option value="in_review">In review</option>
                                <option value="ready_for_committee">Ready for committee</option>
                                <option value="in_committee">In committee</option>
                                <option value="decided">Decided</option>
                            </Select>
                        </div>
                        <Button type="submit" variant="secondary">
                            Search
                        </Button>
                    </form>

                    {applications.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No matching applications found.</p>
                    ) : (
                        <div className="divide-y divide-border">
                            {applications.map((a) => (
                                <div key={a.id} className="flex flex-wrap items-center justify-between gap-3 py-3">
                                    <div>
                                        <Link
                                            href={`/applications/${a.id}`}
                                            className="font-semibold text-foreground hover:text-primary"
                                        >
                                            {a.applicantName}
                                        </Link>
                                        <p className="font-mono text-xs text-muted-foreground">
                                            {a.reference}
                                            {a.assigneeName ? ` · Assigned to ${a.assigneeName}` : ''}
                                        </p>
                                    </div>
                                    <div className="flex items-center gap-2">
                                        <Badge tone={a.status === 'decided' ? 'success' : 'info'}>
                                            {a.statusLabel}
                                        </Badge>
                                        <Link
                                            href={`/applications/${a.id}`}
                                            className="rounded-md border border-border-strong px-3 py-1.5 text-xs font-medium hover:bg-surface-muted"
                                        >
                                            Open case
                                        </Link>
                                    </div>
                                </div>
                            ))}
                        </div>
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
