import React from 'react';
import { Head, Link, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Textarea } from '@/components/ui';

export default function MeetingsIndex({
    meetings,
    calendarEvents,
    canCreateMeeting,
    canCreateCalendar,
}: {
    meetings: {
        id: string;
        title: string;
        scheduledStart: string;
        location?: string | null;
        status: string;
    }[];
    calendarEvents: {
        id: string;
        title: string;
        startAt: string;
        location?: string | null;
        resource?: string | null;
    }[];
    canCreateMeeting: boolean;
    canCreateCalendar: boolean;
}) {
    const meetingForm = useForm({
        title: '',
        scheduled_start: '2026-12-20T10:00',
        location: '',
    });
    const icsForm = useForm({ ics_content: '' });

    return (
        <StaffLayout>
            <Head title="Committee meetings & calendar" />
            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-4">
                    <h1 className="text-2xl font-semibold">Committee meetings &amp; calendar</h1>
                    <a
                        href="/calendar/meetings.ics"
                        className="rounded-md border border-border-strong bg-surface px-4 py-2 text-sm font-medium hover:bg-surface-muted"
                    >
                        Download calendar file
                    </a>
                </div>

                {canCreateMeeting && (
                    <Card className="space-y-4">
                        <h2 className="text-lg font-semibold">Schedule committee meeting</h2>
                        <form
                            onSubmit={(e) => {
                                e.preventDefault();
                                meetingForm.post('/meetings', {
                                    onSuccess: () => meetingForm.reset('title', 'location'),
                                });
                            }}
                            className="grid gap-3 md:grid-cols-4"
                        >
                            <Input
                                aria-label="Meeting title"
                                placeholder="Meeting title"
                                required
                                value={meetingForm.data.title}
                                onChange={(e) => meetingForm.setData('title', e.target.value)}
                            />
                            <Input
                                aria-label="Scheduled start"
                                type="datetime-local"
                                required
                                value={meetingForm.data.scheduled_start}
                                onChange={(e) => meetingForm.setData('scheduled_start', e.target.value)}
                            />
                            <Input
                                aria-label="Location"
                                placeholder="Location / room"
                                value={meetingForm.data.location}
                                onChange={(e) => meetingForm.setData('location', e.target.value)}
                            />
                            <Button type="submit" disabled={meetingForm.processing}>
                                Schedule meeting
                            </Button>
                        </form>
                    </Card>
                )}

                <Card className="space-y-3">
                    <h2 className="text-lg font-semibold">Committee sittings</h2>
                    {meetings.length === 0 ? (
                        <p className="text-sm text-muted-foreground">No committee meetings scheduled yet.</p>
                    ) : (
                        <div className="divide-y divide-border">
                            {meetings.map((m) => (
                                <div key={m.id} className="flex flex-wrap items-center justify-between gap-3 py-3">
                                    <div>
                                        <Link href={`/meetings/${m.id}`} className="font-semibold hover:text-primary">
                                            {m.title}
                                        </Link>
                                        <p className="text-xs text-muted-foreground">
                                            {m.scheduledStart}
                                            {m.location ? ` · ${m.location}` : ''}
                                        </p>
                                    </div>
                                    <Badge tone="info">{m.status}</Badge>
                                </div>
                            ))}
                        </div>
                    )}
                </Card>

                <Card className="space-y-4">
                    <h2 className="text-lg font-semibold">Calendar events ({calendarEvents.length})</h2>
                    <ul className="space-y-2 text-sm">
                        {calendarEvents.map((ev) => (
                            <li key={ev.id} className="rounded bg-surface-muted p-3">
                                <strong>{ev.title}</strong> — {ev.startAt}
                                {ev.location ? ` (${ev.location})` : ''}
                            </li>
                        ))}
                    </ul>

                    {canCreateCalendar && (
                        <form
                            onSubmit={(e) => {
                                e.preventDefault();
                                icsForm.post('/calendar/import', { onSuccess: () => icsForm.reset() });
                            }}
                            className="space-y-2 border-t border-border pt-4"
                        >
                            <label htmlFor="ics_content" className="block text-sm font-medium">
                                Add calendar file (paste .ics content)
                            </label>
                            <Textarea
                                id="ics_content"
                                rows={3}
                                placeholder="BEGIN:VCALENDAR..."
                                value={icsForm.data.ics_content}
                                onChange={(e) => icsForm.setData('ics_content', e.target.value)}
                                required
                            />
                            <Button type="submit" variant="secondary">
                                Import calendar events
                            </Button>
                        </form>
                    )}
                </Card>
            </div>
        </StaffLayout>
    );
}
