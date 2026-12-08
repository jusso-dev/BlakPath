import React, { useState } from 'react';
import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input } from '@/components/ui';

export default function FormShow({
    form,
    invitations,
    responses,
}: {
    form: { id: string; title: string; description?: string | null; status: string };
    invitations: {
        id: string;
        recipientName?: string | null;
        recipientEmail?: string | null;
        status: string;
        shareUrl?: string | null;
    }[];
    responses: {
        id: string;
        respondentName?: string | null;
        answers: Record<string, string>;
        applicationId?: string | null;
        submittedAt: string;
    }[];
}) {
    const [recipientName, setRecipientName] = useState('');
    const [recipientEmail, setRecipientEmail] = useState('');

    return (
        <StaffLayout>
            <Head title={form.title} />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                        <h1 className="text-2xl font-semibold">{form.title}</h1>
                        <p className="text-sm text-muted-foreground">{form.description}</p>
                    </div>
                    <div className="flex items-center gap-2">
                        <Badge tone={form.status === 'published' ? 'success' : 'neutral'}>
                            {form.status}
                        </Badge>
                        {form.status !== 'published' && (
                            <Button
                                onClick={() => router.patch(`/forms/${form.id}`, { status: 'published' })}
                            >
                                Publish form
                            </Button>
                        )}
                        {form.status === 'published' && (
                            <Button
                                variant="outline"
                                onClick={() => router.patch(`/forms/${form.id}`, { status: 'closed' })}
                            >
                                Close form
                            </Button>
                        )}
                    </div>
                </div>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Single-use invitation links</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            router.post(`/forms/${form.id}/invitations`, {
                                recipient_name: recipientName || null,
                                recipient_email: recipientEmail || null,
                            });
                            setRecipientName('');
                            setRecipientEmail('');
                        }}
                        className="grid gap-3 md:grid-cols-3"
                    >
                        <Input
                            placeholder="Recipient name"
                            value={recipientName}
                            onChange={(e) => setRecipientName(e.target.value)}
                        />
                        <Input
                            placeholder="Recipient email (optional)"
                            value={recipientEmail}
                            onChange={(e) => setRecipientEmail(e.target.value)}
                        />
                        <Button type="submit">Create invitation link</Button>
                    </form>

                    <div className="space-y-2">
                        {invitations.map((inv) => (
                            <div key={inv.id} className="flex flex-wrap items-center justify-between gap-2 rounded border border-border p-3 text-sm">
                                <div className="min-w-0 flex-1">
                                    <p className="font-medium">{inv.recipientName || 'Unnamed recipient'}</p>
                                    {inv.shareUrl && (
                                        <p className="truncate font-mono text-xs text-primary">{inv.shareUrl}</p>
                                    )}
                                </div>
                                <div className="flex items-center gap-2">
                                    <Badge tone={inv.status === 'completed' ? 'success' : inv.status === 'revoked' ? 'destructive' : 'info'}>
                                        {inv.status}
                                    </Badge>
                                    {inv.status === 'pending' && (
                                        <Button
                                            variant="outline"
                                            onClick={() => router.delete(`/forms/invitations/${inv.id}`)}
                                        >
                                            Revoke
                                        </Button>
                                    )}
                                </div>
                            </div>
                        ))}
                    </div>
                </Card>

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Submitted responses ({responses.length})</h2>
                    {responses.map((r) => (
                        <div key={r.id} className="rounded border border-border p-4 space-y-2 text-sm">
                            <div className="flex items-center justify-between">
                                <strong>{r.respondentName || 'Respondent'}</strong>
                                <span className="text-xs text-muted-foreground">{r.submittedAt}</span>
                            </div>
                            <pre className="rounded bg-surface-muted p-2 text-xs">
                                {JSON.stringify(r.answers, null, 2)}
                            </pre>
                            {!r.applicationId && (
                                <Button
                                    variant="secondary"
                                    onClick={() =>
                                        router.post(`/forms/${form.id}/responses/${r.id}/case`)
                                    }
                                >
                                    Create application from response
                                </Button>
                            )}
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
