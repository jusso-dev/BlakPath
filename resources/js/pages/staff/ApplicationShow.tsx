import React, { useState } from 'react';
import { Head, Link, router, usePage } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Alert, Badge, Button, Card, Input, Select, Textarea } from '@/components/ui';
import type { SharedPageProps } from '@/types';

interface CaseProps {
    application: {
        id: string;
        reference: string;
        applicantName: string;
        status: string;
        statusLabel: string;
        priority: string;
        currentAssigneeUserId?: string | null;
        currentAssigneeName?: string | null;
        intake?: Record<string, string> | null;
        nextActions: { action: string; label: string }[];
    };
    staffOptions: { id: string; name: string }[];
    history: { id: string; toStatus: string; action: string; actorName?: string | null; createdAt: string }[];
    notes: { id: string; body: string; visibility: string; authorName?: string | null }[];
    evidence: { id: string; fileName: string; status: string; classification?: string | null }[];
    evidenceRequests: { id: string; description: string; status: string }[];
    familyLinks: { id: string; relationship: string; relativeName: string; relativeDeceased: boolean; status: string }[];
    reviews: { id: string; status: string; content: string; reviewerName?: string | null }[];
    decisions: {
        id: string;
        status: string;
        proposedOutcome: string;
        proposedOutcomeLabel: string;
        finalOutcome?: string | null;
        finalOutcomeLabel?: string | null;
        rationale?: string | null;
        tally: { for: number; against: number; abstain: number };
        myVote?: string | null;
    }[];
    certificates: {
        id: string;
        reference: string;
        status: string;
        verificationCode: string;
        signedAt?: string | null;
    }[];
    correspondence: { id: string; kind: string; status: string; subject: string; body: string }[];
}

export default function ApplicationShow(props: CaseProps) {
    const { auth } = usePage<SharedPageProps>().props;
    const { application } = props;

    const [noteBody, setNoteBody] = useState('');
    const [noteVisibility, setNoteVisibility] = useState('staff');
    const [evReqDesc, setEvReqDesc] = useState('');
    const [reviewContent, setReviewContent] = useState('');
    const [proposedOutcome, setProposedOutcome] = useState('confirmed');
    const [rationale, setRationale] = useState('');
    const [relShip, setRelShip] = useState('');
    const [relName, setRelName] = useState('');
    const [relDeceased, setRelDeceased] = useState(false);
    const [letterSubject, setLetterSubject] = useState(`Update on ${application.reference}`);
    const [letterBody, setLetterBody] = useState('Dear {{applicant_name}},\n\nThank you for your application.');
    const [uploadName, setUploadName] = useState('');
    const [uploadB64, setUploadB64] = useState('');

    const confirmedDecision = props.decisions.find(
        (d) => d.status === 'finalised' && d.finalOutcome === 'confirmed',
    );

    const handleFileSelect = (e: React.ChangeEvent<HTMLInputElement>) => {
        const f = e.target.files?.[0];
        if (!f) return;
        setUploadName(f.name);
        const reader = new FileReader();
        reader.onload = () => {
            const raw = String(reader.result ?? '');
            const idx = raw.indexOf(',');
            setUploadB64(idx >= 0 ? raw.slice(idx + 1) : raw);
        };
        reader.readAsDataURL(f);
    };

    return (
        <StaffLayout>
            <Head title={`${application.reference} — ${application.applicantName}`} />
            <div className="space-y-6">
                <div className="flex flex-wrap items-start justify-between gap-4">
                    <div>
                        <p className="font-mono text-xs text-muted-foreground">{application.reference}</p>
                        <h1 className="text-2xl font-semibold">{application.applicantName}</h1>
                        <p className="text-sm text-muted-foreground">
                            Assignee: {application.currentAssigneeName ?? 'Unassigned'} · Priority:{' '}
                            <span className="capitalize">{application.priority}</span>
                        </p>
                    </div>
                    <Badge tone={application.status === 'decided' ? 'success' : 'info'}>
                        {application.statusLabel}
                    </Badge>
                </div>

                <div className="grid gap-6 lg:grid-cols-3">
                    <div className="space-y-6 lg:col-span-2">
                        {/* Evidence & Requests */}
                        <Card className="space-y-4">
                            <h2 className="text-lg font-semibold">Supporting evidence &amp; requests</h2>
                            <div className="space-y-2">
                                {props.evidence.map((e) => (
                                    <div key={e.id} className="flex flex-wrap items-center justify-between gap-2 rounded border border-border p-3 text-sm">
                                        <div>
                                            <p className="font-medium">{e.fileName}</p>
                                            {e.classification && (
                                                <p className="text-xs text-muted-foreground">
                                                    Classification: {e.classification}
                                                </p>
                                            )}
                                        </div>
                                        <div className="flex items-center gap-2">
                                            <Badge tone={e.status === 'clean' ? 'success' : e.status === 'infected' ? 'destructive' : 'warning'}>
                                                {e.status}
                                            </Badge>
                                            {e.status === 'clean' && (
                                                <a
                                                    href={`/evidence/${e.id}/download`}
                                                    className="rounded border border-border-strong px-2.5 py-1 text-xs font-medium hover:bg-surface-muted"
                                                >
                                                    Download
                                                </a>
                                            )}
                                        </div>
                                    </div>
                                ))}
                            </div>

                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    if (!uploadB64) return;
                                    router.post(`/applications/${application.id}/evidence`, {
                                        file_name: uploadName,
                                        content_base64: uploadB64,
                                        receipt_channel: 'in_person',
                                    });
                                }}
                                className="flex flex-wrap items-center gap-2 border-t border-border pt-3"
                            >
                                <input type="file" aria-label="Upload evidence on behalf" onChange={handleFileSelect} className="text-xs" />
                                <Button type="submit" variant="secondary" disabled={!uploadB64}>
                                    Record received document
                                </Button>
                            </form>

                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    router.post(`/applications/${application.id}/evidence-requests`, {
                                        description: evReqDesc,
                                    });
                                    setEvReqDesc('');
                                }}
                                className="flex gap-2 border-t border-border pt-3"
                            >
                                <Input
                                    aria-label="Evidence request description"
                                    placeholder="Request additional supporting information..."
                                    value={evReqDesc}
                                    onChange={(e) => setEvReqDesc(e.target.value)}
                                    required
                                />
                                <Button type="submit" variant="outline">
                                    Request evidence
                                </Button>
                            </form>
                            {props.evidenceRequests.length > 0 && (
                                <ul className="space-y-1 text-xs text-muted-foreground">
                                    {props.evidenceRequests.map((r) => (
                                        <li key={r.id}>
                                            [{r.status}] {r.description}
                                        </li>
                                    ))}
                                </ul>
                            )}
                        </Card>

                        {/* Case Notes */}
                        <Card className="space-y-4">
                            <h2 className="text-lg font-semibold">Case notes</h2>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    router.post(`/applications/${application.id}/notes`, {
                                        body: noteBody,
                                        visibility: noteVisibility,
                                    });
                                    setNoteBody('');
                                }}
                                className="space-y-2"
                            >
                                <Textarea
                                    aria-label="Case note"
                                    rows={2}
                                    placeholder="Record a factual case note..."
                                    value={noteBody}
                                    onChange={(e) => setNoteBody(e.target.value)}
                                    required
                                />
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <Select
                                        aria-label="Note visibility"
                                        className="w-56"
                                        value={noteVisibility}
                                        onChange={(e) => setNoteVisibility(e.target.value)}
                                    >
                                        <option value="staff">Staff only (hidden from portal)</option>
                                        <option value="shared">Shared with applicant</option>
                                    </Select>
                                    <Button type="submit">Add note</Button>
                                </div>
                            </form>
                            <ul className="space-y-2 text-sm">
                                {props.notes.map((n) => (
                                    <li key={n.id} className="rounded bg-surface-muted p-3">
                                        <div className="mb-1 flex justify-between text-xs text-muted-foreground">
                                            <span>{n.authorName ?? 'Staff'}</span>
                                            <span className="uppercase">{n.visibility}</span>
                                        </div>
                                        <p>{n.body}</p>
                                    </li>
                                ))}
                            </ul>
                        </Card>

                        {/* Family Links */}
                        <Card className="space-y-4">
                            <h2 className="text-lg font-semibold">Family links &amp; genealogy</h2>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    router.post(`/applications/${application.id}/family-links`, {
                                        relationship: relShip,
                                        relative_name: relName,
                                        relative_deceased: relDeceased,
                                    });
                                    setRelShip('');
                                    setRelName('');
                                    setRelDeceased(false);
                                }}
                                className="grid gap-2 sm:grid-cols-3"
                            >
                                <Input
                                    placeholder="Relationship (e.g. Grandmother)"
                                    value={relShip}
                                    onChange={(e) => setRelShip(e.target.value)}
                                    required
                                />
                                <Input
                                    placeholder="Relative name"
                                    value={relName}
                                    onChange={(e) => setRelName(e.target.value)}
                                    required
                                />
                                <Button type="submit" variant="secondary">
                                    Record link
                                </Button>
                                <label className="flex items-center gap-2 text-xs sm:col-span-3">
                                    <input
                                        type="checkbox"
                                        checked={relDeceased}
                                        onChange={(e) => setRelDeceased(e.target.checked)}
                                    />
                                    Cultural notice: relative is deceased (show warning banner)
                                </label>
                            </form>
                            {props.familyLinks.map((fl) => (
                                <div key={fl.id} className="flex flex-wrap items-center justify-between gap-2 rounded border border-border p-3 text-sm">
                                    <div>
                                        {fl.relativeDeceased && (
                                            <p className="text-xs font-semibold text-warning">
                                                Cultural notice: record refers to a deceased person
                                            </p>
                                        )}
                                        <p>
                                            <strong>{fl.relationship}:</strong> {fl.relativeName}
                                        </p>
                                    </div>
                                    <div className="flex items-center gap-2">
                                        <Badge tone={fl.status === 'approved' ? 'success' : 'neutral'}>
                                            {fl.status}
                                        </Badge>
                                        {fl.status === 'requested' && (
                                            <Button
                                                variant="outline"
                                                onClick={() =>
                                                    router.patch(`/applications/${application.id}/family-links/${fl.id}`, {
                                                        status: 'approved',
                                                    })
                                                }
                                            >
                                                Approve
                                            </Button>
                                        )}
                                    </div>
                                </div>
                            ))}
                        </Card>

                        {/* Reviews & Committee Governance */}
                        <Card className="space-y-5">
                            <h2 className="text-lg font-semibold">Human review &amp; committee decisions</h2>
                            <Alert tone="info">
                                Every review, vote, and outcome is recorded exclusively by
                                authorised humans inside your organisation.
                            </Alert>

                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    router.post(`/applications/${application.id}/reviews`, {
                                        content: reviewContent,
                                    });
                                    setReviewContent('');
                                }}
                                className="space-y-2"
                            >
                                <Textarea
                                    aria-label="Draft review notes"
                                    rows={3}
                                    placeholder="Record human case review notes..."
                                    value={reviewContent}
                                    onChange={(e) => setReviewContent(e.target.value)}
                                    required
                                />
                                <Button type="submit" variant="secondary">
                                    Save draft review
                                </Button>
                            </form>

                            {props.reviews.map((rev) => (
                                <div key={rev.id} className="rounded border border-border p-3 text-sm space-y-2">
                                    <div className="flex items-center justify-between">
                                        <span className="font-medium">{rev.reviewerName ?? 'Reviewer'}</span>
                                        <Badge tone={rev.status === 'finalised' ? 'success' : 'warning'}>
                                            {rev.status}
                                        </Badge>
                                    </div>
                                    <p>{rev.content}</p>
                                    <div className="flex gap-2">
                                        {rev.status === 'draft' ? (
                                            <Button
                                                variant="outline"
                                                onClick={() =>
                                                    router.patch(`/reviews/${rev.id}`, { action: 'finalise' })
                                                }
                                            >
                                                Finalise review
                                            </Button>
                                        ) : (
                                            <Button
                                                variant="ghost"
                                                onClick={() =>
                                                    router.patch(`/reviews/${rev.id}`, { action: 'reopen' })
                                                }
                                            >
                                                Reopen review
                                            </Button>
                                        )}
                                    </div>
                                </div>
                            ))}

                            <div className="border-t border-border pt-4 space-y-3">
                                <h3 className="font-semibold">Propose committee decision</h3>
                                <form
                                    onSubmit={(e) => {
                                        e.preventDefault();
                                        router.post(`/applications/${application.id}/decisions`, {
                                            proposed_outcome: proposedOutcome,
                                            rationale,
                                        });
                                        setRationale('');
                                    }}
                                    className="space-y-2"
                                >
                                    <Select
                                        aria-label="Proposed outcome"
                                        value={proposedOutcome}
                                        onChange={(e) => setProposedOutcome(e.target.value)}
                                    >
                                        <option value="confirmed">Confirmed</option>
                                        <option value="not_confirmed">Not confirmed</option>
                                        <option value="deferred">Deferred</option>
                                    </Select>
                                    <Input
                                        placeholder="Committee rationale"
                                        value={rationale}
                                        onChange={(e) => setRationale(e.target.value)}
                                    />
                                    <Button type="submit">Propose decision</Button>
                                </form>

                                {props.decisions.map((dec) => (
                                    <div key={dec.id} className="rounded border border-border p-4 space-y-3 text-sm">
                                        <div className="flex flex-wrap items-center justify-between gap-2">
                                            <p className="font-semibold">
                                                Proposed: {dec.proposedOutcomeLabel}
                                                {dec.finalOutcomeLabel ? ` · Final: ${dec.finalOutcomeLabel}` : ''}
                                            </p>
                                            <Badge tone={dec.status === 'finalised' ? 'success' : 'info'}>
                                                {dec.status}
                                            </Badge>
                                        </div>
                                        <p className="text-xs text-muted-foreground">
                                            Tally — For: {dec.tally.for} · Against: {dec.tally.against} · Abstain:{' '}
                                            {dec.tally.abstain}
                                        </p>
                                        {dec.status === 'proposed' && (
                                            <div className="flex flex-wrap gap-2">
                                                <Button
                                                    variant="outline"
                                                    onClick={() =>
                                                        router.patch(`/decisions/${dec.id}`, {
                                                            action: 'vote',
                                                            choice: 'for',
                                                        })
                                                    }
                                                >
                                                    Vote for
                                                </Button>
                                                <Button
                                                    variant="outline"
                                                    onClick={() =>
                                                        router.patch(`/decisions/${dec.id}`, {
                                                            action: 'vote',
                                                            choice: 'against',
                                                        })
                                                    }
                                                >
                                                    Vote against
                                                </Button>
                                                <Button
                                                    variant="outline"
                                                    onClick={() =>
                                                        router.patch(`/decisions/${dec.id}`, {
                                                            action: 'vote',
                                                            choice: 'abstain',
                                                        })
                                                    }
                                                >
                                                    Abstain
                                                </Button>
                                                <Button
                                                    onClick={() =>
                                                        router.patch(`/decisions/${dec.id}`, {
                                                            action: 'finalise',
                                                            final_outcome: dec.proposedOutcome,
                                                        })
                                                    }
                                                >
                                                    Finalise decision
                                                </Button>
                                            </div>
                                        )}
                                    </div>
                                ))}
                            </div>
                        </Card>

                        {/* Certificates */}
                        <Card className="space-y-4">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                                <h2 className="text-lg font-semibold">Confirmation certificates</h2>
                                {confirmedDecision && (
                                    <Button
                                        onClick={() =>
                                            router.post('/certificates', {
                                                application_id: application.id,
                                                decision_id: confirmedDecision.id,
                                            })
                                        }
                                    >
                                        Generate certificate
                                    </Button>
                                )}
                            </div>
                            {props.certificates.length === 0 ? (
                                <p className="text-sm text-muted-foreground">
                                    Certificates become available once a confirmed committee decision
                                    is finalised.
                                </p>
                            ) : (
                                props.certificates.map((c) => (
                                    <div key={c.id} className="rounded border border-border p-4 space-y-2 text-sm">
                                        <div className="flex flex-wrap items-center justify-between gap-2">
                                            <div>
                                                <p className="font-mono font-semibold">{c.reference}</p>
                                                <p className="font-mono text-xs text-muted-foreground">
                                                    Verification code: {c.verificationCode}
                                                </p>
                                            </div>
                                            <Badge tone={c.status === 'signed' ? 'success' : c.status === 'revoked' ? 'destructive' : 'warning'}>
                                                {c.status}
                                            </Badge>
                                        </div>
                                        <div className="flex flex-wrap gap-2">
                                            {c.status === 'draft' && (
                                                <Button onClick={() => router.post(`/certificates/${c.id}/sign`)}>
                                                    Sign and seal certificate
                                                </Button>
                                            )}
                                            {c.status === 'signed' && (
                                                <>
                                                    <a
                                                        href={`/certificates/${c.id}/download`}
                                                        className="rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground hover:bg-primary-hover"
                                                    >
                                                        Download PDF
                                                    </a>
                                                    <Link
                                                        href={`/verify/${c.verificationCode}`}
                                                        className="rounded-md border border-border-strong px-3 py-1.5 text-xs font-medium hover:bg-surface-muted"
                                                    >
                                                        Public verify page
                                                    </Link>
                                                    <Button
                                                        variant="destructive"
                                                        onClick={() =>
                                                            router.post(`/certificates/${c.id}/revoke`, {
                                                                reason: 'Revoked by authorised signatory',
                                                            })
                                                        }
                                                    >
                                                        Revoke
                                                    </Button>
                                                </>
                                            )}
                                        </div>
                                    </div>
                                ))
                            )}
                        </Card>

                        {/* Correspondence */}
                        <Card className="space-y-4">
                            <h2 className="text-lg font-semibold">Correspondence</h2>
                            <form
                                onSubmit={(e) => {
                                    e.preventDefault();
                                    router.post(`/applications/${application.id}/correspondence`, {
                                        kind: 'general',
                                        channel: 'email',
                                        subject: letterSubject,
                                        body: letterBody,
                                    });
                                }}
                                className="space-y-2"
                            >
                                <Input
                                    aria-label="Letter subject"
                                    value={letterSubject}
                                    onChange={(e) => setLetterSubject(e.target.value)}
                                    required
                                />
                                <Textarea
                                    aria-label="Letter body"
                                    rows={3}
                                    value={letterBody}
                                    onChange={(e) => setLetterBody(e.target.value)}
                                    required
                                />
                                <Button type="submit" variant="secondary">
                                    Draft correspondence
                                </Button>
                            </form>
                            {props.correspondence.map((item) => (
                                <div key={item.id} className="flex flex-wrap items-center justify-between gap-2 rounded border border-border p-3 text-sm">
                                    <div>
                                        <p className="font-medium">{item.subject}</p>
                                        <p className="text-xs text-muted-foreground">{item.status}</p>
                                    </div>
                                    <div className="flex gap-2">
                                        <a
                                            href={`/correspondence/${item.id}/letter`}
                                            className="rounded border border-border-strong px-2.5 py-1 text-xs"
                                        >
                                            Letter PDF
                                        </a>
                                        {item.status === 'draft' && (
                                            <Button
                                                variant="outline"
                                                onClick={() =>
                                                    router.post(`/applications/${application.id}/correspondence/${item.id}/send`)
                                                }
                                            >
                                                Send
                                            </Button>
                                        )}
                                    </div>
                                </div>
                            ))}
                        </Card>
                    </div>

                    {/* Workflow Sidebar */}
                    <div className="space-y-6">
                        <Card className="space-y-4">
                            <h2 className="text-base font-semibold">Case workflow</h2>
                            <div className="space-y-2">
                                <Button
                                    variant="secondary"
                                    className="w-full"
                                    onClick={() =>
                                        router.patch(`/applications/${application.id}`, {
                                            assignee_user_id: auth.user?.id ?? '',
                                        })
                                    }
                                >
                                    Assign to me
                                </Button>
                                <Select
                                    aria-label="Assign colleague"
                                    value={application.currentAssigneeUserId ?? ''}
                                    onChange={(e) =>
                                        router.patch(`/applications/${application.id}`, {
                                            assignee_user_id: e.target.value,
                                        })
                                    }
                                >
                                    <option value="">Unassigned</option>
                                    {props.staffOptions.map((s) => (
                                        <option key={s.id} value={s.id}>
                                            {s.name}
                                        </option>
                                    ))}
                                </Select>
                            </div>

                            {application.nextActions.length > 0 && (
                                <div className="space-y-2 border-t border-border pt-3">
                                    <p className="text-xs font-semibold uppercase text-muted-foreground">
                                        Record next step
                                    </p>
                                    {application.nextActions.map((act) => (
                                        <Button
                                            key={act.action}
                                            variant={act.action === 'withdraw' ? 'outline' : 'primary'}
                                            className="w-full"
                                            onClick={() =>
                                                router.patch(`/applications/${application.id}`, {
                                                    transition_action: act.action,
                                                })
                                            }
                                        >
                                            {act.label}
                                        </Button>
                                    ))}
                                </div>
                            )}
                        </Card>

                        <Card className="space-y-2">
                            <h2 className="text-base font-semibold">Status history</h2>
                            <ul className="space-y-2 text-xs text-muted-foreground">
                                {props.history.map((h) => (
                                    <li key={h.id}>
                                        <strong>{h.toStatus}</strong> · {h.action}
                                        <br />
                                        {h.actorName ?? 'System'} · {h.createdAt}
                                    </li>
                                ))}
                            </ul>
                        </Card>
                    </div>
                </div>
            </div>
        </StaffLayout>
    );
}
