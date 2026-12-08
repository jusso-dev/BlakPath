import React from 'react';
import { Head, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select, Textarea } from '@/components/ui';

export default function SettingsCorrespondence({
    templates,
}: {
    templates: {
        id: string;
        name: string;
        kind: string;
        subjectTemplate: string;
        bodyTemplate: string;
        active: boolean;
    }[];
}) {
    const form = useForm({
        name: '',
        kind: 'general',
        subject_template: 'Update regarding {{reference}}',
        body_template: 'Dear {{applicant_name}},\n\n',
    });

    return (
        <StaffLayout>
            <Head title="Letter templates" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Organisation letter templates</h1>
                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Add template</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/settings/correspondence', {
                                onSuccess: () => form.reset('name'),
                            });
                        }}
                        className="space-y-3"
                    >
                        <div className="grid gap-3 sm:grid-cols-2">
                            <Input
                                placeholder="Template name"
                                required
                                value={form.data.name}
                                onChange={(e) => form.setData('name', e.target.value)}
                            />
                            <Select
                                aria-label="Template kind"
                                value={form.data.kind}
                                onChange={(e) => form.setData('kind', e.target.value)}
                            >
                                <option value="general">General</option>
                                <option value="evidence_request">Evidence request</option>
                                <option value="outcome">Outcome</option>
                                <option value="certificate">Certificate</option>
                            </Select>
                        </div>
                        <Input
                            placeholder="Subject template"
                            required
                            value={form.data.subject_template}
                            onChange={(e) => form.setData('subject_template', e.target.value)}
                        />
                        <Textarea
                            rows={4}
                            required
                            value={form.data.body_template}
                            onChange={(e) => form.setData('body_template', e.target.value)}
                        />
                        <Button type="submit">Save template</Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {templates.map((t) => (
                        <div key={t.id} className="py-3 text-sm">
                            <div className="flex items-center justify-between">
                                <p className="font-semibold">{t.name}</p>
                                <Badge tone="info">{t.kind}</Badge>
                            </div>
                            <p className="text-xs text-muted-foreground">{t.subjectTemplate}</p>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
