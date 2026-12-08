import React, { useState } from 'react';
import { Head, Link, router } from '@inertiajs/react';
import { ApplicantLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input } from '@/components/ui';

interface PortalCase {
    id: string;
    reference: string;
    applicantName: string;
    status: string;
    statusLabel: string;
    canWithdraw: boolean;
}

export default function PortalShow({
    application,
    history,
    sharedNotes,
    evidenceRequests,
    uploads,
    recordedOutcome,
}: {
    application: PortalCase;
    history: { id: string; toStatusLabel: string; action: string; createdAt: string }[];
    sharedNotes: { id: string; body: string; createdAt?: string | null }[];
    evidenceRequests: { id: string; description: string; status: string }[];
    uploads: { id: string; fileName: string; status: string; sizeBytes: number }[];
    recordedOutcome?: { label: string; finalisedAt?: string | null } | null;
}) {
    const [fileName, setFileName] = useState('');
    const [fileBase64, setFileBase64] = useState('');
    const [confirmWithdraw, setConfirmWithdraw] = useState(false);
    const [withdrawReason, setWithdrawReason] = useState('');

    const onFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
        const file = e.target.files?.[0];
        if (!file) return;
        setFileName(file.name);
        const reader = new FileReader();
        reader.onload = () => {
            const raw = String(reader.result ?? '');
            const idx = raw.indexOf(',');
            setFileBase64(idx >= 0 ? raw.slice(idx + 1) : raw);
        };
        reader.readAsDataURL(file);
    };

    const upload = (e: React.FormEvent) => {
        e.preventDefault();
        if (!fileName || !fileBase64) return;
        router.post(`/portal/${application.id}/evidence`, {
            file_name: fileName,
            content_base64: fileBase64,
            declared_content_type: fileName.endsWith('.pdf') ? 'application/pdf' : 'text/plain',
        });
    };

    return (
        <ApplicantLayout>
            <Head title={`Application ${application.reference}`} />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                        <p className="font-mono text-xs text-muted-foreground">{application.reference}</p>
                        <h1 className="text-2xl font-semibold">{application.applicantName}</h1>
                    </div>
                    <Badge tone="info">{application.statusLabel}</Badge>
                </div>

                {recordedOutcome && (
                    <Alert tone="success" title="Recorded outcome">
                        Outcome recorded by authorised community representatives:{' '}
                        <strong>{recordedOutcome.label}</strong>.
                    </Alert>
                )}

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Open information requests</h2>
                    {evidenceRequests.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No open requests at this time.</p>
                    ) : (
                        <ul className="space-y-2 text-sm">
                            {evidenceRequests.map((req) => (
                                <li key={req.id} className="rounded-lg bg-surface-muted p-3">
                                    <p>{req.description}</p>
                                    <p className="mt-1 text-xs text-muted-foreground">Status: {req.status}</p>
                                </li>
                            ))}
                        </ul>
                    )}
                </Card>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Send a document</h2>
                    <p className="text-xs text-muted-foreground">
                        Uploaded files are held in quarantine and checked for safety before the
                        organisation can open them.
                    </p>
                    <form onSubmit={upload} className="space-y-3">
                        <input
                            type="file"
                            aria-label="Choose supporting document"
                            onChange={onFileChange}
                            className="block w-full text-sm"
                        />
                        <Button type="submit" disabled={!fileBase64}>
                            Upload document
                        </Button>
                    </form>
                    {uploads.length > 0 && (
                        <ul className="space-y-2 border-t border-border pt-3 text-sm">
                            {uploads.map((u) => (
                                <li key={u.id} className="flex items-center justify-between">
                                    <span>{u.fileName}</span>
                                    <Badge tone={u.status === 'clean' ? 'success' : 'warning'}>
                                        {u.status}
                                    </Badge>
                                </li>
                            ))}
                        </ul>
                    )}
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Shared messages</h2>
                    {sharedNotes.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No messages yet.</p>
                    ) : (
                        <ul className="space-y-2 text-sm">
                            {sharedNotes.map((n) => (
                                <li key={n.id} className="rounded-lg bg-surface-muted p-3">
                                    <p>{n.body}</p>
                                </li>
                            ))}
                        </ul>
                    )}
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Recorded history</h2>
                    <ul className="space-y-1 text-sm text-muted-foreground">
                        {history.map((h) => (
                            <li key={h.id}>
                                {h.toStatusLabel} ({h.action}) — {h.createdAt}
                            </li>
                        ))}
                    </ul>
                </Card>

                {application.canWithdraw && (
                    <Card className="space-y-3">
                        <h2 className="text-lg font-semibold">Withdraw application</h2>
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                checked={confirmWithdraw}
                                onChange={(e) => setConfirmWithdraw(e.target.checked)}
                            />
                            I want to withdraw this application
                        </label>
                        <Input
                            placeholder="Optional reason"
                            value={withdrawReason}
                            onChange={(e) => setWithdrawReason(e.target.value)}
                        />
                        <Button
                            variant="destructive"
                            disabled={!confirmWithdraw}
                            onClick={() =>
                                router.post(`/portal/${application.id}/withdraw`, {
                                    confirm_withdraw: confirmWithdraw,
                                    reason: withdrawReason || null,
                                })
                            }
                        >
                            Withdraw this application
                        </Button>
                    </Card>
                )}

                <p className="text-sm text-muted-foreground">
                    Need help? Visit our{' '}
                    <Link href="/support" className="text-primary underline">
                        support page
                    </Link>
                    .
                </p>
            </div>
        </ApplicantLayout>
    );
}
