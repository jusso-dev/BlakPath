import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

export default function SettingsRetention({
    policies,
    holds,
    destructionRegister,
}: {
    policies: {
        id: string;
        resourceType: string;
        jurisdiction?: string | null;
        retentionDays?: number | null;
        action: string;
        active: boolean;
        createdBySelf: boolean;
    }[];
    holds: { id: string; resourceType: string; resourceId: string; reason: string; releasedAt?: string | null }[];
    destructionRegister: { id: string; resourceType: string; resourceId: string; authorityReference: string; destroyedAt: string }[];
}) {
    const policyForm = useForm({
        resource_type: 'applications',
        jurisdiction: 'NSW',
        retention_days: 2555,
        action: 'anonymise',
        disposal_authority_ref: 'GA28',
    });
    const holdForm = useForm({ resource_type: 'application', resource_id: '', reason: '' });

    return (
        <StaffLayout>
            <Head title="Retention & legal holds" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Records retention &amp; legal holds</h1>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Draft retention policy (two-person activation)</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            policyForm.post('/settings/retention/policies');
                        }}
                        className="grid gap-3 md:grid-cols-5"
                    >
                        <Select
                            aria-label="Resource type"
                            value={policyForm.data.resource_type}
                            onChange={(e) => policyForm.setData('resource_type', e.target.value)}
                        >
                            <option value="applications">Applications</option>
                            <option value="form_responses">Form responses</option>
                        </Select>
                        <Input
                            placeholder="Jurisdiction"
                            value={policyForm.data.jurisdiction}
                            onChange={(e) => policyForm.setData('jurisdiction', e.target.value)}
                        />
                        <Input
                            type="number"
                            placeholder="Days"
                            value={policyForm.data.retention_days}
                            onChange={(e) => policyForm.setData('retention_days', Number(e.target.value))}
                        />
                        <Select
                            aria-label="Retention action"
                            value={policyForm.data.action}
                            onChange={(e) => policyForm.setData('action', e.target.value)}
                        >
                            <option value="anonymise">Anonymise</option>
                            <option value="retain">Retain permanently</option>
                        </Select>
                        <Button type="submit">Create draft</Button>
                    </form>
                    <div className="divide-y divide-border pt-2">
                        {policies.map((p) => (
                            <div key={p.id} className="flex items-center justify-between py-2 text-sm">
                                <span>
                                    {p.resourceType} ({p.jurisdiction}) — {p.action} after {p.retentionDays}d
                                </span>
                                <div className="flex items-center gap-2">
                                    <Badge tone={p.active ? 'success' : 'warning'}>
                                        {p.active ? 'Active' : 'Pending second approval'}
                                    </Badge>
                                    {!p.active && !p.createdBySelf && (
                                        <Button
                                            variant="outline"
                                            onClick={() =>
                                                router.post(`/settings/retention/policies/${p.id}/activate`)
                                            }
                                        >
                                            Activate
                                        </Button>
                                    )}
                                </div>
                            </div>
                        ))}
                    </div>
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Legal holds</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            holdForm.post('/settings/retention/holds', {
                                onSuccess: () => holdForm.reset('resource_id', 'reason'),
                            });
                        }}
                        className="grid gap-3 md:grid-cols-3"
                    >
                        <Input
                            placeholder="Application / Resource ID"
                            required
                            value={holdForm.data.resource_id}
                            onChange={(e) => holdForm.setData('resource_id', e.target.value)}
                        />
                        <Input
                            placeholder="Legal hold reason"
                            required
                            value={holdForm.data.reason}
                            onChange={(e) => holdForm.setData('reason', e.target.value)}
                        />
                        <Button type="submit" variant="secondary">
                            Place hold
                        </Button>
                    </form>
                    {holds.map((h) => (
                        <div key={h.id} className="flex items-center justify-between rounded border border-border p-3 text-sm">
                            <span>
                                {h.resourceType}/{h.resourceId} — {h.reason}
                            </span>
                            {h.releasedAt ? (
                                <Badge tone="neutral">Released</Badge>
                            ) : (
                                <Button
                                    variant="outline"
                                    onClick={() => router.delete(`/settings/retention/holds/${h.id}`)}
                                >
                                    Release hold
                                </Button>
                            )}
                        </div>
                    ))}
                </Card>

                {destructionRegister.length > 0 && (
                    <Card className="space-y-2 text-xs">
                        <h2 className="text-base font-semibold">Destruction register</h2>
                        {destructionRegister.map((d) => (
                            <p key={d.id}>
                                {d.destroyedAt} · {d.resourceType}/{d.resourceId} ({d.authorityReference})
                            </p>
                        ))}
                    </Card>
                )}
            </div>
        </StaffLayout>
    );
}
