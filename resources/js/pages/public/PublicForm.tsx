import React, { useState } from 'react';
import { Head, router, usePage } from '@inertiajs/react';
import { Wordmark } from '@/layouts/Layouts';
import { Alert, Button, Card, Input, Textarea } from '@/components/ui';
import type { SharedPageProps } from '@/types';

interface FormField {
    id: string;
    label: string;
    type: string;
    required?: boolean;
}

interface PublicFormData {
    title: string;
    description?: string | null;
    fields: FormField[];
    recipientName?: string | null;
    draftAnswers?: Record<string, string> | null;
}

export default function PublicForm({
    token,
    form,
}: {
    token: string;
    form: PublicFormData | null;
}) {
    const { status, error } = usePage<SharedPageProps>().props;
    const [respondentName, setRespondentName] = useState(form?.recipientName ?? '');
    const [respondentEmail, setRespondentEmail] = useState('');
    const [answers, setAnswers] = useState<Record<string, string>>(form?.draftAnswers ?? {});
    const [submitting, setSubmitting] = useState(false);

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        setSubmitting(true);
        router.post(
            `/form/${encodeURIComponent(token)}`,
            {
                respondent_name: respondentName || null,
                respondent_email: respondentEmail || null,
                answers,
            },
            { onFinish: () => setSubmitting(false) },
        );
    };

    const isSubmitted =
        typeof window !== 'undefined' &&
        new URLSearchParams(window.location.search).get('submitted') === '1';

    return (
        <div className="min-h-screen bg-muted px-4 py-10">
            <div className="mx-auto max-w-2xl space-y-6">
                <Wordmark />
                {status && <Alert tone="success">{status}</Alert>}
                {error && <Alert tone="destructive">{error}</Alert>}

                {isSubmitted ? (
                    <Card className="space-y-3">
                        <h1 className="text-2xl font-semibold">Thank you for your response</h1>
                        <p className="text-sm text-muted-foreground">
                            Your information has been securely received by the organisation. This
                            single-use link has now been closed.
                        </p>
                    </Card>
                ) : !form ? (
                    <Card className="space-y-3">
                        <h1 className="text-2xl font-semibold">This form link is no longer active</h1>
                        <p className="text-sm text-muted-foreground">
                            The link may have already been completed, revoked, or expired. Please
                            contact the organisation if you need a fresh link.
                        </p>
                    </Card>
                ) : (
                    <Card className="space-y-5">
                        <div>
                            <h1 className="text-2xl font-semibold">{form.title}</h1>
                            {form.description && (
                                <p className="mt-1 text-sm text-muted-foreground">{form.description}</p>
                            )}
                        </div>
                        <form onSubmit={submit} className="space-y-4">
                            <div>
                                <label htmlFor="respondent_name" className="mb-1 block text-sm font-medium">
                                    Your name
                                </label>
                                <Input
                                    id="respondent_name"
                                    value={respondentName}
                                    onChange={(e) => setRespondentName(e.target.value)}
                                    required
                                />
                            </div>
                            <div>
                                <label htmlFor="respondent_email" className="mb-1 block text-sm font-medium">
                                    Email (optional)
                                </label>
                                <Input
                                    id="respondent_email"
                                    type="email"
                                    value={respondentEmail}
                                    onChange={(e) => setRespondentEmail(e.target.value)}
                                />
                            </div>
                            {form.fields.map((f) => (
                                <div key={f.id}>
                                    <label htmlFor={`field-${f.id}`} className="mb-1 block text-sm font-medium">
                                        {f.label}
                                        {f.required && <span className="text-destructive"> *</span>}
                                    </label>
                                    {f.type === 'textarea' ? (
                                        <Textarea
                                            id={`field-${f.id}`}
                                            rows={3}
                                            required={f.required}
                                            value={answers[f.id] ?? ''}
                                            onChange={(e) =>
                                                setAnswers((prev) => ({ ...prev, [f.id]: e.target.value }))
                                            }
                                        />
                                    ) : (
                                        <Input
                                            id={`field-${f.id}`}
                                            required={f.required}
                                            value={answers[f.id] ?? ''}
                                            onChange={(e) =>
                                                setAnswers((prev) => ({ ...prev, [f.id]: e.target.value }))
                                            }
                                        />
                                    )}
                                </div>
                            ))}
                            <Button type="submit" disabled={submitting}>
                                Submit response
                            </Button>
                        </form>
                    </Card>
                )}
            </div>
            <Head title={form?.title ?? 'Form'} />
        </div>
    );
}
