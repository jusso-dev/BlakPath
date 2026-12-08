import React, { useState } from 'react';
import { Head, Link, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input } from '@/components/ui';

export default function AuditLog({
    events,
    chainIntegrity,
    filters,
}: {
    events: {
        id: string;
        occurredAt: string;
        action: string;
        resourceType: string;
        resourceId?: string | null;
        result: string;
        reason?: string | null;
        hashPrefix: string;
    }[];
    chainIntegrity: { valid: boolean; checkedCount: number; headHash?: string | null };
    filters: { action?: string | null; denials: boolean };
}) {
    const [action, setAction] = useState(filters.action ?? '');
    const [denials, setDenials] = useState(filters.denials);

    return (
        <StaffLayout>
            <Head title="Audit trail" />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <h1 className="text-2xl font-semibold">Append-only audit trail</h1>
                    <div className="flex gap-2">
                        <Link
                            href="/audit/review"
                            className="rounded-md bg-primary px-3.5 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                        >
                            Monthly review
                        </Link>
                        <a
                            href="/audit/export"
                            className="rounded-md border border-border-strong bg-surface px-3.5 py-2 text-sm font-medium hover:bg-surface-muted"
                        >
                            Export CSV
                        </a>
                    </div>
                </div>

                <Alert
                    tone={chainIntegrity.valid ? 'success' : 'destructive'}
                    title={chainIntegrity.valid ? 'Hash chain verified intact' : 'Hash chain integrity failure'}
                >
                    Verified {chainIntegrity.checkedCount} audit events.
                </Alert>

                <Card className="space-y-4">
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            router.get('/audit', {
                                action: action || undefined,
                                denials: denials ? '1' : undefined,
                            });
                        }}
                        className="flex flex-wrap items-center gap-3"
                    >
                        <div className="flex-1">
                            <Input
                                aria-label="Filter by action"
                                placeholder="Filter by action (e.g. certificate.signed)"
                                value={action}
                                onChange={(e) => setAction(e.target.value)}
                            />
                        </div>
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                checked={denials}
                                onChange={(e) => setDenials(e.target.checked)}
                            />
                            Denials only
                        </label>
                        <Button type="submit" variant="secondary">
                            Filter
                        </Button>
                    </form>

                    <div className="overflow-x-auto">
                        <table className="w-full text-left text-xs">
                            <thead className="border-b border-border text-muted-foreground">
                                <tr>
                                    <th className="py-2 pr-3">Time</th>
                                    <th className="py-2 pr-3">Action</th>
                                    <th className="py-2 pr-3">Resource</th>
                                    <th className="py-2 pr-3">Result</th>
                                    <th className="py-2">Hash</th>
                                </tr>
                            </thead>
                            <tbody className="divide-y divide-border">
                                {events.map((e) => (
                                    <tr key={e.id}>
                                        <td className="py-2 pr-3 font-mono">{e.occurredAt}</td>
                                        <td className="py-2 pr-3 font-mono font-medium">{e.action}</td>
                                        <td className="py-2 pr-3">{e.resourceType}</td>
                                        <td className="py-2 pr-3">
                                            <Badge tone={e.result === 'success' ? 'success' : 'destructive'}>
                                                {e.result}
                                            </Badge>
                                        </td>
                                        <td className="py-2 font-mono text-muted-foreground">{e.hashPrefix}…</td>
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    </div>
                </Card>
            </div>
        </StaffLayout>
    );
}
