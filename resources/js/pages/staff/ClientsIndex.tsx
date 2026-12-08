import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Button, Card, Input, Select } from '@/components/ui';

export default function ClientsIndex({
    clients,
    teams,
    canCreate,
    canAssignTeam,
}: {
    clients: {
        id: string;
        displayName: string;
        contactEmail?: string | null;
        contactPhone?: string | null;
        assignedTeamId?: string | null;
        assignedTeamName?: string | null;
    }[];
    teams: { id: string; name: string }[];
    canCreate: boolean;
    canAssignTeam: boolean;
}) {
    const form = useForm({
        display_name: '',
        contact_email: '',
        contact_phone: '',
        assigned_team_id: '',
    });

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/clients', { onSuccess: () => form.reset() });
    };

    return (
        <StaffLayout>
            <Head title="Clients" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Client directory</h1>
                {canCreate && (
                    <Card className="space-y-4">
                        <h2 className="text-lg font-semibold">Add client record</h2>
                        <form onSubmit={submit} className="grid gap-3 md:grid-cols-4">
                            <Input
                                placeholder="Full name"
                                required
                                value={form.data.display_name}
                                onChange={(e) => form.setData('display_name', e.target.value)}
                            />
                            <Input
                                placeholder="Email (optional)"
                                value={form.data.contact_email}
                                onChange={(e) => form.setData('contact_email', e.target.value)}
                            />
                            <Select
                                aria-label="Assign team"
                                value={form.data.assigned_team_id}
                                onChange={(e) => form.setData('assigned_team_id', e.target.value)}
                            >
                                <option value="">No team assigned</option>
                                {teams.map((t) => (
                                    <option key={t.id} value={t.id}>
                                        {t.name}
                                    </option>
                                ))}
                            </Select>
                            <Button type="submit" disabled={form.processing}>
                                Add client
                            </Button>
                        </form>
                    </Card>
                )}

                <Card className="divide-y divide-border">
                    {clients.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No client records visible.</p>
                    ) : (
                        clients.map((c) => (
                            <div key={c.id} className="flex flex-wrap items-center justify-between gap-3 py-3">
                                <div>
                                    <p className="font-semibold">{c.displayName}</p>
                                    <p className="text-xs text-muted-foreground">
                                        {c.contactEmail || 'No email'} · Team:{' '}
                                        {c.assignedTeamName || 'Unassigned'}
                                    </p>
                                </div>
                                {canAssignTeam && (
                                    <Select
                                        aria-label={`Assign team for ${c.displayName}`}
                                        className="w-48"
                                        value={c.assignedTeamId ?? ''}
                                        onChange={(e) =>
                                            router.patch(`/clients/${c.id}`, {
                                                assigned_team_id: e.target.value || null,
                                            })
                                        }
                                    >
                                        <option value="">Unassigned</option>
                                        {teams.map((t) => (
                                            <option key={t.id} value={t.id}>
                                                {t.name}
                                            </option>
                                        ))}
                                    </Select>
                                )}
                            </div>
                        ))
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
