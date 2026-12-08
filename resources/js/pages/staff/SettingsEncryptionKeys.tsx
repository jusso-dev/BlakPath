import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card } from '@/components/ui';

export default function SettingsEncryptionKeys({
    keyInfo,
}: {
    keyInfo?: {
        custodyMode: string;
        kmsKeyArn: string;
        keyVersion: number;
        status: string;
        validationStatus: string;
        lastHealthAt?: string | null;
        lastHealthState?: string | null;
        region: string;
    } | null;
}) {
    return (
        <StaffLayout>
            <Head title="Encryption keys" />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <h1 className="text-2xl font-semibold">Organisation encryption key custody</h1>
                    <Button onClick={() => router.post('/settings/encryption-keys/health-check')}>
                        Run key health check
                    </Button>
                </div>
                {keyInfo && (
                    <Card className="space-y-4">
                        <div className="flex items-center justify-between">
                            <h2 className="text-lg font-semibold">Current key details</h2>
                            <Badge tone={keyInfo.status === 'active' ? 'success' : 'destructive'}>
                                {keyInfo.status}
                            </Badge>
                        </div>
                        <dl className="grid gap-3 text-sm sm:grid-cols-2">
                            <div>
                                <dt className="text-xs uppercase text-muted-foreground">Custody mode</dt>
                                <dd className="font-mono">{keyInfo.custodyMode}</dd>
                            </div>
                            <div>
                                <dt className="text-xs uppercase text-muted-foreground">Region</dt>
                                <dd className="font-mono">{keyInfo.region}</dd>
                            </div>
                            <div className="sm:col-span-2">
                                <dt className="text-xs uppercase text-muted-foreground">Key ARN</dt>
                                <dd className="break-all font-mono text-xs">{keyInfo.kmsKeyArn}</dd>
                            </div>
                            <div>
                                <dt className="text-xs uppercase text-muted-foreground">Version</dt>
                                <dd>v{keyInfo.keyVersion}</dd>
                            </div>
                            <div>
                                <dt className="text-xs uppercase text-muted-foreground">Last health check</dt>
                                <dd>
                                    {keyInfo.lastHealthState ?? 'Unknown'} ({keyInfo.lastHealthAt ?? '—'})
                                </dd>
                            </div>
                        </dl>
                    </Card>
                )}
            </div>
        </StaffLayout>
    );
}
