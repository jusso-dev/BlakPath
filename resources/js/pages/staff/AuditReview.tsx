import React, { useState } from 'react';
import { Head, router } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

export default function AuditReview({
    reviews,
}: {
    reviews: { id: string; periodMonth: string; outcome: string; createdAt?: string | null }[];
}) {
    const [periodMonth, setPeriodMonth] = useState('2026-12');
    const [outcome, setOutcome] = useState('no_issues_found');
    const [checkedDenials, setCheckedDenials] = useState(true);
    const [checkedBreakGlass, setCheckedBreakGlass] = useState(true);

    return (
        <StaffLayout>
            <Head title="Monthly audit review" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Monthly audit review</h1>
                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Record monthly review acknowledgement</h2>
                    <form
                        onSubmit={(e) => {
                            e.preventDefault();
                            router.post('/audit/review', {
                                period_month: periodMonth,
                                outcome,
                                checklist: {
                                    reviewedDenials: checkedDenials,
                                    reviewedBreakGlass: checkedBreakGlass,
                                },
                            });
                        }}
                        className="space-y-3"
                    >
                        <div className="grid gap-3 sm:grid-cols-2">
                            <Input
                                aria-label="Period month"
                                value={periodMonth}
                                onChange={(e) => setPeriodMonth(e.target.value)}
                                required
                            />
                            <Select
                                aria-label="Review outcome"
                                value={outcome}
                                onChange={(e) => setOutcome(e.target.value)}
                            >
                                <option value="no_issues_found">No issues found</option>
                                <option value="follow_up_required">Follow-up required</option>
                            </Select>
                        </div>
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                checked={checkedDenials}
                                onChange={(e) => setCheckedDenials(e.target.checked)}
                            />
                            Reviewed access denials
                        </label>
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                checked={checkedBreakGlass}
                                onChange={(e) => setCheckedBreakGlass(e.target.checked)}
                            />
                            Reviewed break-glass and export activity
                        </label>
                        <Button type="submit">Record review</Button>
                    </form>
                </Card>

                <Card className="divide-y divide-border">
                    {reviews.map((r) => (
                        <div key={r.id} className="flex items-center justify-between py-3 text-sm">
                            <span className="font-mono font-semibold">{r.periodMonth}</span>
                            <Badge tone="success">{r.outcome}</Badge>
                        </div>
                    ))}
                </Card>
            </div>
        </StaffLayout>
    );
}
