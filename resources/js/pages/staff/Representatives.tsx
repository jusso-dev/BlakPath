import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

export default function Representatives({
    authorisations,
    members,
}: {
    authorisations: {
        id: string;
        subjectName: string;
        representativeName: string;
        purpose: string;
        status: string;
    }[];
    members: { id: string; name: string }[];
}) {
    const form = useForm({
        subject_user_id: members[0]?.id ?? '',
        representative_user_id: members[1]?.id ?? members[0]?.id ?? '',
        purpose: 'Assist with Confirmation of Aboriginality application',
    });

    return (
        <StaffLayout>
            <Head title="Representatives" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Authorised representatives</h1>
                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Request representative authorisation</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            form.post('/representatives');
                        }}
                        className="grid gap-3 md:grid-cols-4"
                    >
                        <Select
                            aria-label="Applicant / Subject"
                            value={form.data.subject_user_id}
                            onChange={(e) => form.setData('subject_user_id', e.target.value)}
                        >
                            {members.map((m) => (
                                <option key={m.id} value={m.id}>
                                    Subject: {m.name}
                                </option>
                            ))}
                        </Select>
                        <Select
                            aria-label="Representative"
                            value={form.data.representative_user_id}
                            onChange={(e) => form.setData('representative_user_id', e.target.value)}
                        >
                            {members.map((m) => (
                                <option key={m.id} value={m.id}>
                                    Rep: {m.name}
                                </option>
                            ))}
                        </Select>
                        <Input
                            placeholder="Purpose"
                            required
                            value={form.data.purpose}
                            onChange={(e) => form.setData('purpose', e.target.value)}
                        />
                        <Button type="submit" disabled={form.processing}>
                            Request
                        </Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {authorisations.map((a) => (
                        <div key={a.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                            <div>
                                <p className="font-medium">
                                    {a.representativeName} acting for {a.subjectName}
                                </p>
                                <p className="text-xs text-muted-foreground">{a.purpose}</p>
                            </div>
                            <div className="flex items-center gap-2">
                                <Badge tone={a.status === 'active' ? 'success' : 'warning'}>
                                    {a.status}
                                </Badge>
                                {a.status === 'pending' && (
                                    <Button
                                        variant="outline"
                                        onClick={() =>
                                            router.patch(`/representatives/${a.id}`, {
                                                action: 'activate',
                                            })
                                        }
                                    >
                                        Activate
                                    </Button>
                                )}
                                {a.status !== 'revoked' && (
                                    <Button
                                        variant="ghost"
                                        onClick={() =>
                                            router.patch(`/representatives/${a.id}`, {
                                                action: 'revoke',
                                            })
                                        }
                                    >
                                        Revoke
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
