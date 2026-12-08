import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

export default function Consents({
    consents,
    members,
}: {
    consents: {
        id: string;
        subjectName: string;
        purpose: string;
        status: string;
        grantedAt: string;
        notes?: string | null;
    }[];
    members: { id: string; name: string }[];
}) {
    const form = useForm({
        subject_user_id: members[0]?.id ?? '',
        purpose: 'representative_access',
        notes: '',
    });

    return (
        <StaffLayout>
            <Head title="Consents" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Consent grants</h1>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Record consent grant</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/consents', { onSuccess: () => form.reset('notes') });
                        }}
                        className="grid gap-3 md:grid-cols-4"
                    >
                        <Select
                            aria-label="Subject"
                            value={form.data.subject_user_id}
                            onChange={(e) => form.setData('subject_user_id', e.target.value)}
                        >
                            {members.map((m) => (
                                <option key={m.id} value={m.id}>
                                    {m.name}
                                </option>
                            ))}
                        </Select>
                        <Input
                            placeholder="Purpose"
                            required
                            value={form.data.purpose}
                            onChange={(e) => form.setData('purpose', e.target.value)}
                        />
                        <Input
                            placeholder="Notes (optional)"
                            value={form.data.notes}
                            onChange={(e) => form.setData('notes', e.target.value)}
                        />
                        <Button type="submit" disabled={form.processing}>
                            Record grant
                        </Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {consents.map((c) => (
                        <div key={c.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                            <div>
                                <p className="font-medium">
                                    {c.subjectName} — <span className="font-mono">{c.purpose}</span>
                                </p>
                                <p className="text-xs text-muted-foreground">Granted: {c.grantedAt}</p>
                            </div>
                            <div className="flex items-center gap-2">
                                <Badge tone={c.status === 'granted' ? 'success' : 'neutral'}>
                                    {c.status}
                                </Badge>
                                {c.status === 'granted' && (
                                    <Button
                                        variant="outline"
                                        onClick={() => router.delete(`/consents/${c.id}`)}
                                    >
                                        Withdraw
                                    </Button>
                                )}
                            </div>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
