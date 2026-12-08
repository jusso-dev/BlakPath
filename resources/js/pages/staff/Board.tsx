import React from 'react';
import { Head, router, useForm } from '@inertiajs/react';
import { StaffLayout } from '@/layouts/Layouts';
import { Badge, Button, Card, Input, Select } from '@/components/ui';

interface TaskItem {
    id: string;
    title: string;
    description?: string | null;
    status: string;
    priority: string;
}

const COLUMNS = [
    { id: 'todo', label: 'To do' },
    { id: 'in_progress', label: 'In progress' },
    { id: 'blocked', label: 'Blocked' },
    { id: 'done', label: 'Done' },
];

export default function Board({ tasks }: { tasks: TaskItem[] }) {
    const form = useForm({ title: '', description: '', priority: 'normal', status: 'todo' });

    const submit = (e: React.FormEvent) => {
        e.preventDefault();
        form.post('/board/tasks', { onSuccess: () => form.reset('title', 'description') });
    };

    return (
        <StaffLayout>
            <Head title="Work board" />
            <div className="space-y-6">
                <h1 className="text-2xl font-semibold">Work board</h1>

                <Card className="space-y-3">
                    <h2 className="text-base font-semibold">Add task</h2>
                    <form onSubmit={submit} className="grid gap-3 md:grid-cols-4">
                        <Input
                            aria-label="Task title"
                            placeholder="Task title"
                            required
                            value={form.data.title}
                            onChange={(e) => form.setData('title', e.target.value)}
                        />
                        <Input
                            aria-label="Task description"
                            placeholder="Details (optional)"
                            value={form.data.description}
                            onChange={(e) => form.setData('description', e.target.value)}
                        />
                        <Select
                            aria-label="Task priority"
                            value={form.data.priority}
                            onChange={(e) => form.setData('priority', e.target.value)}
                        >
                            <option value="low">Low</option>
                            <option value="normal">Normal</option>
                            <option value="high">High</option>
                            <option value="urgent">Urgent</option>
                        </Select>
                        <Button type="submit" disabled={form.processing}>
                            Add task
                        </Button>
                    </form>
                </Card>

                <div className="grid gap-4 md:grid-cols-4">
                    {COLUMNS.map((col) => {
                        const colTasks = tasks.filter((t) => t.status === col.id);
                        return (
                            <div key={col.id} className="rounded-xl border border-border bg-surface-muted/70 p-4 space-y-3">
                                <div className="flex items-center justify-between">
                                    <h2 className="text-sm font-semibold">{col.label}</h2>
                                    <Badge tone="neutral">{colTasks.length}</Badge>
                                </div>
                                <div className="space-y-3">
                                    {colTasks.map((task) => (
                                        <div key={task.id} className="rounded-lg border border-border bg-surface p-3 space-y-2 text-sm shadow-sm">
                                            <p className="font-medium">{task.title}</p>
                                            {task.description && (
                                                <p className="text-xs text-muted-foreground">{task.description}</p>
                                            )}
                                            <div className="flex items-center gap-2 pt-1">
                                                <Select
                                                    aria-label={`Move ${task.title}`}
                                                    value={task.status}
                                                    onChange={(e) =>
                                                        router.post(`/board/tasks/${task.id}/move`, {
                                                            status: e.target.value,
                                                        })
                                                    }
                                                >
                                                    {COLUMNS.map((c) => (
                                                        <option key={c.id} value={c.id}>
                                                            {c.label}
                                                        </option>
                                                    ))}
                                                </Select>
                                                <Button
                                                    variant="ghost"
                                                    onClick={() => router.delete(`/board/tasks/${task.id}`)}
                                                >
                                                    Remove
                                                </Button>
                                            </div>
                                        </div>
                                    ))}
                                </div>
                            </div>
                        );
                    })}
                </div>
            </div>
        </StaffLayout>
    );
}
