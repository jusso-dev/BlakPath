import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

export default function SettingsPeople({
    members,
    invitations,
    roles,
}: {
    members: {
        id: string;
        name: string;
        email: string;
        status: string;
        roles: string[];
        roleSlugs: string[];
        isSelf: boolean;
    }[];
    invitations: {
        id: string;
        email: string;
        roleName: string;
        status: string;
        joinUrl?: string | null;
    }[];
    roles: { id: string; slug: string; name: string }[];
}) {
    const inviteForm = useForm({ email: '', role_slug: roles[0]?.slug ?? 'intake-officer' });

    return (
        <StaffLayout>
            <Head title="People & memberships" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">People &amp; organisation access</h1>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Invite a staff member</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            inviteForm.post('/settings/people/invitations', {
                                onSuccess: () => inviteForm.reset('email'),
                            });
                        }}
                        className="grid gap-3 md:grid-cols-3"
                    >
                        <Input
                            type="email"
                            placeholder="colleague@organisation.org.au"
                            required
                            value={inviteForm.data.email}
                            onChange={(e) => inviteForm.setData('email', e.target.value)}
                        />
                        <Select
                            aria-label="Role"
                            value={inviteForm.data.role_slug}
                            onChange={(e) => inviteForm.setData('role_slug', e.target.value)}
                        >
                            {roles.map((r) => (
                                <option key={r.id} value={r.slug}>
                                    {r.name}
                                </option>
                            ))}
                        </Select>
                        <Button type="submit" disabled={inviteForm.processing}>
                            Send invitation
                        </Button>
                    </form>
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Pending &amp; recent invitations</h2>
                    {invitations.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No invitations created.</p>
                    ) : (
                        invitations.map((inv) => (
                            <div key={inv.id} className="flex flex-wrap items-center justify-between gap-2 rounded border border-border p-3 text-sm">
                                <div className="min-w-0 flex-1">
                                    <p className="font-medium">
                                        {inv.email} — {inv.roleName}
                                    </p>
                                    {inv.joinUrl && (
                                        <p className="truncate font-mono text-xs text-primary">
                                            {inv.joinUrl}
                                        </p>
                                    )}
                                </div>
                                <div className="flex items-center gap-2">
                                    <Badge tone={inv.status === 'accepted' ? 'success' : 'warning'}>
                                        {inv.status}
                                    </Badge>
                                    {inv.status === 'pending' && (
                                        <Button
                                            variant="outline"
                                            onClick={() =>
                                                router.delete(`/settings/people/invitations/${inv.id}`)
                                            }
                                        >
                                            Revoke
                                        </Button>
                                    )}
                                </div>
                            </div>
                        ))
                    )}
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Members</h2>
                    <div className="divide-y divide-border">
                        {members.map((m) => (
                            <div key={m.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                                <div>
                                    <p className="font-semibold">
                                        {m.name} {m.isSelf && <span className="text-xs text-muted-foreground">(you)</span>}
                                    </p>
                                    <p className="text-xs text-muted-foreground">
                                        {m.email} · {m.roles.join(', ')}
                                    </p>
                                </div>
                                <div className="flex items-center gap-2">
                                    <Badge tone={m.status === 'active' ? 'success' : 'destructive'}>
                                        {m.status}
                                    </Badge>
                                    {!m.isSelf && (
                                        <Button
                                            variant="outline"
                                            onClick={() =>
                                                router.patch(`/settings/people/memberships/${m.id}`, {
                                                    status: m.status === 'active' ? 'suspended' : 'active',
                                                })
                                            }
                                        >
                                            {m.status === 'active' ? 'Suspend' : 'Reinstate'}
                                        </Button>
                                    )}
                                </div>
                            </div>
                        ))}
                    </div>
                </Card>
            </div>
        </StaffLayout>
    );
}
