import { Head, Link } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

interface Stats {
    totalApplications: number;
    needsAttention: number;
    upcomingMeetings: number;
    overdueTasks: number;
    pipeline: Record<string, number>;
    tasksByColumn: Record<string, number>;
    evidenceQueue: { quarantined: number; clean: number; total: number };
    governance: { reviews: number; decisions: number };
}

export default function Dashboard({ stats }: { stats: Stats }) {
    const pipelineEntries = Object.entries(stats.pipeline);
    const maxPipeline = Math.max(1, ...pipelineEntries.map(([, v]) => v));
    const taskEntries = Object.entries(stats.tasksByColumn);

    return (
        <StaffLayout>
            <Head title="Dashboard" />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-4">
                    <div>
                        <h1 className="text-2xl font-semibold">Workspace dashboard</h1>
                        <p className="text-sm text-muted-foreground">
                            Overview of active Confirmation of Aboriginality work in your
                            organisation.
                        </p>
                    </div>
                    <Link
                        href="/applications"
                        className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                    >
                        Open applications
                    </Link>
                </div>

                <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
                    <MetricCard label="Applications" value={stats.totalApplications} href="/applications" />
                    <MetricCard label="Needs attention" value={stats.needsAttention} href="/applications" />
                    <MetricCard label="Upcoming meetings" value={stats.upcomingMeetings} href="/meetings" />
                    <MetricCard label="Overdue tasks" value={stats.overdueTasks} href="/board" />
                </div>

                <div className="grid gap-6 lg:grid-cols-2">
                    <Card className="space-y-4">
                        <h2 className="text-lg font-semibold">Applications by stage</h2>
                        <div className="space-y-2">
                            {pipelineEntries.map(([stage, count]) => (
                                <div key={stage} className="space-y-1 text-xs">
                                    <div className="flex justify-between">
                                        <span className="capitalize">{stage.replace(/_/g, ' ')}</span>
                                        <span className="font-mono font-semibold">{count}</span>
                                    </div>
                                    <div className="h-2 rounded-full bg-surface-muted">
                                        <div
                                            className="h-2 rounded-full bg-primary"
                                            style={{ width: `${Math.round((count / maxPipeline) * 100)}%` }}
                                        />
                                    </div>
                                </div>
                            ))}
                        </div>
                    </Card>

                    <div className="space-y-6">
                        <Card className="space-y-3">
                            <h2 className="text-lg font-semibold">Tasks by board column</h2>
                            <div className="grid grid-cols-2 gap-3 text-sm">
                                {taskEntries.map(([col, count]) => (
                                    <div key={col} className="rounded-lg bg-surface-muted p-3">
                                        <p className="text-xs capitalize text-muted-foreground">
                                            {col.replace(/_/g, ' ')}
                                        </p>
                                        <p className="text-xl font-semibold">{count}</p>
                                    </div>
                                ))}
                            </div>
                        </Card>

                        <Card className="grid grid-cols-2 gap-4 text-sm">
                            <div>
                                <h2 className="font-semibold">Evidence queue</h2>
                                <p className="mt-1 text-muted-foreground">
                                    Quarantined: <strong>{stats.evidenceQueue.quarantined}</strong>
                                </p>
                                <p className="text-muted-foreground">
                                    Verified clean: <strong>{stats.evidenceQueue.clean}</strong>
                                </p>
                            </div>
                            <div>
                                <h2 className="font-semibold">Governance activity</h2>
                                <p className="mt-1 text-muted-foreground">
                                    Recorded reviews: <strong>{stats.governance.reviews}</strong>
                                </p>
                                <p className="text-muted-foreground">
                                    Committee decisions: <strong>{stats.governance.decisions}</strong>
                                </p>
                            </div>
                        </Card>
                    </div>
                </div>
            </div>
        </StaffLayout>
    );
}

function MetricCard({ label, value, href }: { label: string; value: number; href: string }) {
    return (
        <Link href={href} className="block rounded-xl border border-border bg-surface p-5 shadow-sm hover:border-primary">
            <p className="text-xs font-medium uppercase tracking-wide text-muted-foreground">{label}</p>
            <p className="mt-2 text-3xl font-semibold">{value}</p>
        </Link>
    );
}
