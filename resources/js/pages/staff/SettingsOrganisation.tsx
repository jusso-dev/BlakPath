import React from 'react';
import { Head, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Textarea } from '@/components/ui';

export default function SettingsOrganisation({
    organisation,
    settings,
    domains,
}: {
    organisation: {
        legalName: string;
        tradingName?: string | null;
        abn?: string | null;
        slug: string;
        status: string;
        region: string;
        publicApplicationsOpen: boolean;
    };
    settings?: {
        staffIdleTimeoutSeconds: number;
        publicGuidance?: { intro?: string } | null;
        eligibilityGuidance?: { criteria?: string } | null;
    } | null;
    domains: { id: string; domain: string; verified: boolean; verificationToken?: string | null }[];
}) {
    const form = useForm({
        trading_name: organisation.tradingName ?? '',
        public_applications_open: organisation.publicApplicationsOpen,
        staff_idle_timeout_seconds: settings?.staffIdleTimeoutSeconds ?? 2700,
        public_intro: settings?.publicGuidance?.intro ?? '',
        eligibility_criteria: settings?.eligibilityGuidance?.criteria ?? '',
    });
    const domainForm = useForm({ domain: '' });

    return (
        <StaffLayout>
            <Head title="Organisation settings" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Organisation settings</h1>
                <Card className="space-y-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <div>
                            <h2 className="text-lg font-semibold">{organisation.legalName}</h2>
                            <p className="text-xs text-muted-foreground">
                                Slug: {organisation.slug} · Region: {organisation.region}
                                {organisation.abn ? ` · ABN ${organisation.abn}` : ''}
                            </p>
                        </div>
                        <Badge tone="success">{organisation.status}</Badge>
                    </div>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.patch('/settings/organisation');
                        }}
                        className="space-y-4"
                    >
                        <div>
                            <label htmlFor="trading_name" className="mb-1 block text-sm font-medium">
                                Display / trading name
                            </label>
                            <Input
                                id="trading_name"
                                value={form.data.trading_name}
                                onChange={(e) => form.setData('trading_name', e.target.value)}
                            />
                        </div>
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                checked={form.data.public_applications_open}
                                onChange={(e) => form.setData('public_applications_open', e.target.checked)}
                            />
                            List organisation in public directory and accept online applications
                        </label>
                        <div>
                            <label htmlFor="idle_timeout" className="mb-1 block text-sm font-medium">
                                Staff idle session timeout (seconds, 1800–3600)
                            </label>
                            <Input
                                id="idle_timeout"
                                type="number"
                                min={1800}
                                max={3600}
                                value={form.data.staff_idle_timeout_seconds}
                                onChange={(e) =>
                                    form.setData('staff_idle_timeout_seconds', Number(e.target.value))
                                }
                            />
                        </div>
                        <div>
                            <label htmlFor="public_intro" className="mb-1 block text-sm font-medium">
                                Public application guidance
                            </label>
                            <Textarea
                                id="public_intro"
                                rows={3}
                                value={form.data.public_intro}
                                onChange={(e) => form.setData('public_intro', e.target.value)}
                            />
                        </div>
                        <Button type="submit" disabled={form.processing}>
                            Save organisation settings
                        </Button>
                    </form>
                </Card>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Verified email domains</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            domainForm.post('/settings/organisation/domains', {
                                onSuccess: () => domainForm.reset(),
                            });
                        }}
                        className="flex gap-2"
                    >
                        <Input
                            placeholder="council.org.au"
                            required
                            value={domainForm.data.domain}
                            onChange={(e) => domainForm.setData('domain', e.target.value)}
                        />
                        <Button type="submit" variant="secondary">
                            Add domain
                        </Button>
                    </form>
                    <div className="space-y-2 text-sm">
                        {domains.map((d) => (
                            <div key={d.id} className="flex items-center justify-between rounded border border-border p-3">
                                <div>
                                    <p className="font-mono font-medium">{d.domain}</p>
                                    {d.verificationToken && (
                                        <p className="font-mono text-xs text-muted-foreground">
                                            TXT: {d.verificationToken}
                                        </p>
                                    )}
                                </div>
                                <Badge tone={d.verified ? 'success' : 'warning'}>
                                    {d.verified ? 'Verified' : 'Pending DNS'}
                                </Badge>
                            </div>
                        ))}
                    </div>
                </Card>
            </div>
        </StaffLayout>
    );
}
