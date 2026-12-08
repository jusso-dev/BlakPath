import React from 'react';
import { Head, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Button, Card, Input, Textarea } from '@/components/ui';

export default function SettingsCertificate({
    templates,
}: {
    templates: {
        id: string;
        version: number;
        wording: string;
        signatoryName: string;
        signatoryRole: string;
    }[];
}) {
    const latest = templates[0];
    const form = useForm({
        wording: latest?.wording ?? '',
        signatory_name: latest?.signatoryName ?? '',
        signatory_role: latest?.signatoryRole ?? '',
    });

    return (
        <StaffLayout>
            <Head title="Certificate template" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Certificate template</h1>
                <Card className="space-y-4">
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/settings/certificate');
                        }}
                        className="space-y-4"
                    >
                        <div>
                            <label htmlFor="wording" className="mb-1 block text-sm font-medium">
                                Certificate wording
                            </label>
                            <Textarea
                                id="wording"
                                rows={4}
                                required
                                value={form.data.wording}
                                onChange={(e) => form.setData('wording', e.target.value)}
                            />
                        </div>
                        <div className="grid gap-3 sm:grid-cols-2">
                            <div>
                                <label htmlFor="sig_name" className="mb-1 block text-sm font-medium">
                                    Signatory name
                                </label>
                                <Input
                                    id="sig_name"
                                    required
                                    value={form.data.signatory_name}
                                    onChange={(e) => form.setData('signatory_name', e.target.value)}
                                />
                            </div>
                            <div>
                                <label htmlFor="sig_role" className="mb-1 block text-sm font-medium">
                                    Signatory role
                                </label>
                                <Input
                                    id="sig_role"
                                    required
                                    value={form.data.signatory_role}
                                    onChange={(e) => form.setData('signatory_role', e.target.value)}
                                />
                            </div>
                        </div>
                        <Button type="submit" disabled={form.processing}>
                            Save new template version
                        </Button>
                    </form>
                </Card>

                <Card className="space-y-2 text-sm">
                    <h2 className="text-base font-semibold">Template version history</h2>
                    {templates.map((t) => (
                        <div key={t.id} className="rounded bg-surface-muted p-3">
                            <p className="font-semibold">
                                v{t.version} — {t.signatoryName} ({t.signatoryRole})
                            </p>
                            <p className="text-xs text-muted-foreground">{t.wording}</p>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
