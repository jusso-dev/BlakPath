import { Head, Link } from '@inertiajs/react';
import { ShieldCheck, FileCheck2, Users } from 'lucide-react';
import { PublicLayout } from '@/layouts/Layouts';
import { Card } from '@/components/ui';

export default function Landing() {
    return (
        <PublicLayout>
            <Head title="Community-controlled Confirmation of Aboriginality" />
            <div className="space-y-10">
                <section className="rounded-2xl border border-border bg-surface p-8 shadow-sm sm:p-12">
                    <p className="text-sm font-semibold uppercase tracking-wide text-primary">
                        Community-controlled case workspace
                    </p>
                    <h1 className="mt-3 max-w-3xl text-3xl font-semibold sm:text-5xl">
                        Community-controlled confirmation, with a clearer path for everyone.
                    </h1>
                    <p className="mt-4 max-w-2xl text-base text-muted-foreground">
                        BlakPath helps authorised Aboriginal and Torres Strait Islander organisations
                        receive applications, hold supporting evidence safely, coordinate committee
                        meetings, and seal verifiable certificates — while keeping every decision
                        strictly in human hands.
                    </p>
                    <div className="mt-8 flex flex-wrap gap-3">
                        <Link
                            href="/sign-in"
                            className="rounded-md bg-primary px-5 py-2.5 text-sm font-semibold text-primary-foreground hover:bg-primary-hover"
                        >
                            Sign in to your organisation
                        </Link>
                        <Link
                            href="/organisations"
                            className="rounded-md border border-border-strong bg-surface px-5 py-2.5 text-sm font-semibold text-foreground hover:bg-surface-muted"
                        >
                            Find an organisation
                        </Link>
                        <Link
                            href="/verify"
                            className="rounded-md border border-border-strong bg-surface px-5 py-2.5 text-sm font-semibold text-foreground hover:bg-surface-muted"
                        >
                            Verify a certificate
                        </Link>
                    </div>
                </section>

                <section className="rounded-2xl bg-charcoal p-8 text-off-white">
                    <h2 className="text-xl font-semibold text-off-white">
                        The software facilitates. Community decides.
                    </h2>
                    <p className="mt-2 max-w-3xl text-sm text-off-white-warm">
                        BlakPath never determines Aboriginality. There is no scoring, ranking,
                        prediction, or automated approval anywhere in this platform. Authority rests
                        solely with authorised people inside each community organisation.
                    </p>
                </section>

                <section className="grid gap-6 md:grid-cols-3">
                    <Card className="space-y-3">
                        <ShieldCheck className="h-6 w-6 text-primary" aria-hidden="true" />
                        <h2 className="text-lg font-semibold">Strict tenant isolation</h2>
                        <p className="text-sm text-muted-foreground">
                            Each organisation&apos;s records, evidence, and audit chain are isolated
                            in Australian infrastructure with fail-secure malware quarantine.
                        </p>
                    </Card>
                    <Card className="space-y-3">
                        <Users className="h-6 w-6 text-primary" aria-hidden="true" />
                        <h2 className="text-lg font-semibold">Built for non-technical staff</h2>
                        <p className="text-sm text-muted-foreground">
                            Calm workflows for intake, genealogy, Elder review, committee sittings,
                            quorum attestation, and respectful applicant correspondence.
                        </p>
                    </Card>
                    <Card className="space-y-3">
                        <FileCheck2 className="h-6 w-6 text-primary" aria-hidden="true" />
                        <h2 className="text-lg font-semibold">Verifiable certificates</h2>
                        <p className="text-sm text-muted-foreground">
                            Sealed certificates include a verification code and QR link that third
                            parties can check without exposing private applicant records.
                        </p>
                    </Card>
                </section>
            </div>
        </PublicLayout>
    );
}
