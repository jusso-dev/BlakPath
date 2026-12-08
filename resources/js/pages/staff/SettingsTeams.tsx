import React, { useState } from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Button, Card, Input, Select } from '@/components/ui';

export default function SettingsTeams({
    teams,
    groups,
    staffMembers,
    canManage,
}: {
    teams: { id: string; name: string; members: { userId: string; name: string; role: string }[] }[];
    groups: { id: string; name: string; members: { userId: string; name: string }[] }[];
    staffMembers: { id: string; name: string }[];
    canManage: boolean;
}) {
    const teamForm = useForm({ name: '', description: '' });
    const groupForm = useForm({ name: '', description: '' });
    const [selectedMember, setSelectedMember] = useState(staffMembers[0]?.id ?? '');

    return (
        <StaffLayout>
            <Head title="Teams & groups" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Teams &amp; staff groups</h1>

                {canManage && (
                    <div className="grid gap-6 md:grid-cols-2">
                        <Card className="space-y-3">
                            <h2 className="text-base font-semibold">Create team</h2>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    teamForm.post('/settings/teams', {
                                        onSuccess: () => teamForm.reset(),
                                    });
                                }}
                                className="flex gap-2"
                            >
                                <Input
                                    placeholder="Team name"
                                    required
                                    value={teamForm.data.name}
                                    onChange={(e) => teamForm.setData('name', e.target.value)}
                                />
                                <Button type="submit">Add</Button>
                            </form>
                        </Card>
                        <Card className="space-y-3">
                            <h2 className="text-base font-semibold">Create group</h2>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    groupForm.post('/settings/groups', {
                                        onSuccess: () => groupForm.reset(),
                                    });
                                }}
                                className="flex gap-2"
                            >
                                <Input
                                    placeholder="Group name"
                                    required
                                    value={groupForm.data.name}
                                    onChange={(e) => groupForm.setData('name', e.target.value)}
                                />
                                <Button type="submit" variant="secondary">
                                    Add
                                </Button>
                            </form>
                        </Card>
                    </div>
                )}

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Teams</h2>
                    {teams.map((t) => (
                        <div key={t.id} className="rounded border border-border p-4 space-y-3">
                            <p className="font-semibold">{t.name}</p>
                            <ul className="space-y-1 text-sm">
                                {t.members.map((m) => (
                                    <li key={m.userId} className="flex items-center justify-between">
                                        <span>
                                            {m.name} ({m.role})
                                        </span>
                                        {canManage && (
                                            <Button
                                                variant="ghost"
                                                onClick={() =>
                                                    router.delete(`/settings/teams/${t.id}/members/${m.userId}`)
                                                }
                                            >
                                                Remove
                                            </Button>
                                        )}
                                    </li>
                                ))}
                            </ul>
                            {canManage && staffMembers.length > 0 && (
                                <div className="flex gap-2">
                                    <Select
                                        aria-label={`Add member to ${t.name}`}
                                        value={selectedMember}
                                        onChange={(e) => setSelectedMember(e.target.value)}
                                    >
                                        {staffMembers.map((s) => (
                                            <option key={s.id} value={s.id}>
                                                {s.name}
                                            </option>
                                        ))}
                                    </Select>
                                    <Button
                                        variant="outline"
                                        onClick={() =>
                                            router.post(`/settings/teams/${t.id}/members`, {
                                                user_id: selectedMember,
                                            })
                                        }
                                    >
                                        Add member
                                    </Button>
                                </div>
                            )}
                        </div>
                    ))}
                </Card>

                {groups.length > 0 && (
                    <Card className="space-y-2">
                        <h2 className="text-lg font-semibold">Staff groups</h2>
                        {groups.map((g) => (
                            <p key={g.id} className="text-sm">
                                {g.name} ({g.members.length} members)
                            </p>
                        ))}
                    </Card>
                )}
            </div>
        </StaffLayout>
    );
}
