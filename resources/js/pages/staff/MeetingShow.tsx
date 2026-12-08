import React, { useState } from 'react';
import { Head, Link, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select, Textarea } from '@/components/ui';

export default function MeetingShow({
    meeting,
    agenda,
    availableApplications,
    conflicts,
}: {
    meeting: {
        id: string;
        title: string;
        scheduledStart: string;
        location?: string | null;
        status: string;
        minutes?: string | null;
        quorumPresent?: boolean | null;
        quorumNote?: string | null;
    };
    agenda: { id: string; applicationId: string; reference: string; applicantName: string }[];
    availableApplications: { id: string; reference: string; applicantName: string }[];
    conflicts: { id: string; userName: string; status: string; reason?: string | null }[];
}) {
    const [selectedApp, setSelectedApp] = useState(availableApplications[0]?.id ?? '');
    const [minutes, setMinutes] = useState(meeting.minutes ?? '');
    const [quorumNote, setQuorumNote] = useState(meeting.quorumNote ?? '');
    const [conflictApp, setConflictApp] = useState(availableApplications[0]?.id ?? '');
    const [conflictReason, setConflictReason] = useState('');

    return (
        <StaffLayout>
            <Head title={meeting.title} />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                        <h1 className="text-2xl font-semibold">{meeting.title}</h1>
                        <p className="text-sm text-muted-foreground">
                            {meeting.scheduledStart}
                            {meeting.location ? ` · ${meeting.location}` : ''}
                        </p>
                    </div>
                    <Badge tone="info">{meeting.status}</Badge>
                </div>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Agenda cases</h2>
                    <div className="flex gap-2">
                        <Select
                            aria-label="Add application to agenda"
                            value={selectedApp}
                            onChange={(e) => setSelectedApp(e.target.value)}
                        >
                            {availableApplications.map((a) => (
                                <option key={a.id} value={a.id}>
                                    {a.reference} — {a.applicantName}
                                </option>
                            ))}
                        </Select>
                        <Button
                            disabled={!selectedApp}
                            onClick={() =>
                                router.post(`/meetings/${meeting.id}/agenda`, {
                                    application_id: selectedApp,
                                })
                            }
                        >
                            Add to agenda
                        </Button>
                    </div>
                    <ul className="space-y-2 text-sm">
                        {agenda.map((item) => (
                            <li key={item.id} className="flex items-center justify-between rounded bg-surface-muted p-3">
                                <Link href={`/applications/${item.applicationId}`} className="font-medium hover:text-primary">
                                    {item.reference} — {item.applicantName}
                                </Link>
                            </li>
                        ))}
                    </ul>
                </Card>

                <div className="grid gap-6 md:grid-cols-2">
                    <Card className="space-y-3">
                        <h2 className="text-lg font-semibold">Quorum attestation</h2>
                        <p className="text-sm text-muted-foreground">
                            Current record:{' '}
                            {meeting.quorumPresent === true
                                ? 'Quorum confirmed'
                                : meeting.quorumPresent === false
                                  ? 'Quorum not met'
                                  : 'Not yet attested'}
                        </p>
                        <Input
                            placeholder="Quorum note"
                            value={quorumNote}
                            onChange={(e) => setQuorumNote(e.target.value)}
                        />
                        <div className="flex gap-2">
                            <Button
                                onClick={() =>
                                    router.post(`/meetings/${meeting.id}/quorum`, {
                                        quorum_present: true,
                                        quorum_note: quorumNote || null,
                                    })
                                }
                            >
                                Attest quorum present
                            </Button>
                            <Button
                                variant="outline"
                                onClick={() =>
                                    router.post(`/meetings/${meeting.id}/quorum`, {
                                        quorum_present: false,
                                        quorum_note: quorumNote || null,
                                    })
                                }
                            >
                                Record no quorum
                            </Button>
                        </div>
                    </Card>

                    <Card className="space-y-3">
                        <h2 className="text-lg font-semibold">Conflicts of interest</h2>
                        <Select
                            aria-label="Case for conflict declaration"
                            value={conflictApp}
                            onChange={(e) => setConflictApp(e.target.value)}
                        >
                            {availableApplications.map((a) => (
                                <option key={a.id} value={a.id}>
                                    {a.reference} — {a.applicantName}
                                </option>
                            ))}
                        </Select>
                        <Input
                            placeholder="Reason for conflict declaration"
                            value={conflictReason}
                            onChange={(e) => setConflictReason(e.target.value)}
                        />
                        <Button
                            variant="outline"
                            disabled={!conflictApp}
                            onClick={() =>
                                router.post(`/meetings/${meeting.id}/conflicts`, {
                                    application_id: conflictApp,
                                    reason: conflictReason || null,
                                })
                            }
                        >
                            Declare conflict
                        </Button>
                        {conflicts.map((c) => (
                            <p key={c.id} className="text-xs text-muted-foreground">
                                {c.userName} ({c.status}): {c.reason ?? 'Declared'}
                            </p>
                        ))}
                    </Card>
                </div>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Meeting minutes</h2>
                    <Textarea
                        aria-label="Meeting minutes"
                        rows={5}
                        value={minutes}
                        onChange={(e) => setMinutes(e.target.value)}
                    />
                    <Button
                        onClick={() =>
                            router.post(`/meetings/${meeting.id}/minutes`, { minutes })
                        }
                    >
                        Save minutes
                    </Button>
                </Card>
            </div>
        </StaffLayout>
    );
}
