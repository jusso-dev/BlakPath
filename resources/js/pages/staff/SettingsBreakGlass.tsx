import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card } from '@/components/ui';

export default function SettingsBreakGlass({
    requests,
}: {
    requests: {
        id: string;
        supportCaseRef: string;
        purpose: string;
        scope: string;
        status: string;
        durationMinutes: number;
    }[];
}) {
    return (
        <StaffLayout>
            <Head title="Break-glass approvals" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Emergency break-glass approvals</h1>
                <Card className="divide-y divide-border">
                    {requests.length === 0 ? (
                        <p className="text-sm text-muted-foreground">
                            No emergency support access requests for your organisation.
                        </p>
                    ) : (
                        requests.map((r) => (
                            <div key={r.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                                <div>
                                    <p className="font-mono font-semibold">
                                        {r.supportCaseRef} ({r.durationMinutes} min · {r.scope})
                                    </p>
                                    <p className="text-xs text-muted-foreground">{r.purpose}</p>
                                </div>
                                <div className="flex items-center gap-2">
                                    <Badge tone={r.status === 'approved' ? 'success' : 'warning'}>
                                        {r.status}
                                    </Badge>
                                    {r.status === 'requested' && (
                                        <>
                                            <Button
                                                onClick={() =>
                                                    router.post(`/settings/break-glass/${r.id}`, {
                                                        action: 'approve',
                                                    })
                                                }
                                            >
                                                Approve
                                            </Button>
                                            <Button
                                                variant="destructive"
                                                onClick={() =>
                                                    router.post(`/settings/break-glass/${r.id}`, {
                                                        action: 'deny',
                                                        reason: 'Denied by organisation approver',
                                                    })
                                                }
                                            >
                                                Deny
                                            </Button>
                                        </>
                                    )}
                                    {(r.status === 'approved' || r.status === 'active') && (
                                        <Button
                                            variant="destructive"
                                            onClick={() =>
                                                router.post(`/settings/break-glass/${r.id}`, {
                                                    action: 'revoke',
                                                })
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
            </div>
        </StaffLayout>
    );
}
