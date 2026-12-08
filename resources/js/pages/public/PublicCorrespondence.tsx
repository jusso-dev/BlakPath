import { Head } from '@inertiajs/react';
import { Wordmark } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

interface LetterData {
    organisationName: string;
    subject: string;
    body: string;
    sentAt?: string | null;
    hasCertificate: boolean;
}

export default function PublicCorrespondence({
    token,
    letter,
}: {
    token: string;
    letter: LetterData | null;
}) {
    return (
        <div className="min-h-screen bg-muted px-4 py-10">
            <Head title={letter?.subject ?? 'Correspondence'} />
            <div className="mx-auto max-w-2xl space-y-6">
                <Wordmark />
                {!letter ? (
                    <Card className="space-y-2">
                        <h1 className="text-2xl font-semibold">Letter unavailable</h1>
                        <p className="text-sm text-muted-foreground">
                            This correspondence link is invalid or has expired.
                        </p>
                    </Card>
                ) : (
                    <Card className="space-y-4">
                        <p className="text-xs font-semibold uppercase tracking-wide text-primary">
                            {letter.organisationName}
                        </p>
                        <h1 className="text-2xl font-semibold">{letter.subject}</h1>
                        {letter.sentAt && (
                            <p className="text-xs text-muted-foreground">Sent: {letter.sentAt}</p>
                        )}
                        <pre className="whitespace-pre-wrap rounded-lg bg-surface-muted p-4 font-sans text-sm">
                            {letter.body}
                        </pre>
                        {letter.hasCertificate && (
                            <a
                                href={`/c/${encodeURIComponent(token)}/certificate`}
                                className="inline-flex rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
                            >
                                Download certificate (PDF)
                            </a>
                        )}
                    </Card>
                )}
            </div>
        </div>
    );
}
