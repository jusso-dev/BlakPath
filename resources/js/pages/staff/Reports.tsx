import React, { useState } from 'react';
import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Select } from '@/components/ui';

export default function Reports({
    exports,
    canExport,
}: {
    exports: { id: string; exportType: string; status: string; rowCount?: number | null; createdAt?: string | null }[];
    canExport: boolean;
}) {
    const [exportType, setExportType] = useState('applications');

    return (
        <StaffLayout>
            <Head title="Reports & exports" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Reports &amp; spreadsheet exports</h1>
                {canExport && (
                    <Card className="space-y-3">
                        <h2 className="text-lg font-semibold">Request formula-safe CSV export</h2>
                        <div className="flex gap-3">
                            <Select
                                aria-label="Export dataset"
                                className="max-w-xs"
                                value={exportType}
                                onChange={(e) => setExportType(e.target.value)}
                            >
                                <option value="applications">Applications register</option>
                                <option value="decisions">Committee decisions</option>
                                <option value="certificates">Certificates register</option>
                            </Select>
                            <Button
                                onClick={() => router.post('/reports', { export_type: exportType })}
                            >
                                Generate CSV export
                            </Button>
                        </div>
                    </Card>
                )}

                <Card className="divide-y divide-border">
                    {exports.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No exports requested yet.</p>
                    ) : (
                        exports.map((e) => (
                            <div key={e.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                                <div>
                                    <p className="font-medium capitalize">{e.exportType}</p>
                                    <p className="text-xs text-muted-foreground">
                                        Rows: {e.rowCount ?? '—'} · {e.createdAt}
                                    </p>
                                </div>
                                <div className="flex items-center gap-2">
                                    <Badge tone={e.status === 'ready' ? 'success' : 'warning'}>
                                        {e.status}
                                    </Badge>
                                    {e.status === 'ready' && (
                                        <a
                                            href={`/reports/${e.id}/download`}
                                            className="rounded border border-border-strong px-3 py-1 text-xs font-medium hover:bg-surface-muted"
                                        >
                                            Download CSV
                                        </a>
                                    )}
                                </div>
                            </div>
                        ))
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
