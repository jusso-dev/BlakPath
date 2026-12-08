import React from 'react';
import { AlertCircle, CheckCircle2, Info, AlertTriangle } from 'lucide-react';

type ButtonVariant = 'primary' | 'secondary' | 'outline' | 'destructive' | 'ghost';

export function Button({
    variant = 'primary',
    className = '',
    children,
    ...props
}: React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: ButtonVariant }) {
    const styles: Record<ButtonVariant, string> = {
        primary: 'bg-primary text-primary-foreground hover:bg-primary-hover',
        secondary: 'bg-secondary text-secondary-foreground hover:bg-border',
        outline: 'border border-border-strong bg-surface text-foreground hover:bg-surface-muted',
        destructive: 'bg-destructive text-destructive-foreground hover:bg-destructive-hover',
        ghost: 'bg-transparent text-foreground hover:bg-surface-muted',
    };
    return (
        <button
            className={`inline-flex items-center justify-center gap-2 rounded-md px-4 py-2 text-sm font-medium transition-colors disabled:opacity-50 ${styles[variant]} ${className}`}
            {...props}
        >
            {children}
        </button>
    );
}

export function Card({
    className = '',
    children,
}: {
    className?: string;
    children: React.ReactNode;
}) {
    return (
        <div className={`rounded-xl border border-border bg-surface p-6 shadow-sm ${className}`}>
            {children}
        </div>
    );
}

type Tone = 'info' | 'success' | 'warning' | 'destructive' | 'neutral';

export function Badge({
    tone = 'neutral',
    children,
}: {
    tone?: Tone;
    children: React.ReactNode;
}) {
    const map: Record<Tone, string> = {
        success: 'bg-status-success-surface text-status-success border-status-success/30',
        warning: 'bg-status-warning-surface text-status-warning border-status-warning/30',
        destructive: 'bg-status-destructive-surface text-status-destructive border-status-destructive/30',
        info: 'bg-status-info-surface text-status-info border-status-info/30',
        neutral: 'bg-status-neutral-surface text-status-neutral border-border',
    };
    const Icon =
        tone === 'success'
            ? CheckCircle2
            : tone === 'warning'
              ? AlertTriangle
              : tone === 'destructive'
                ? AlertCircle
                : Info;
    return (
        <span className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium ${map[tone]}`}>
            <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {children}
        </span>
    );
}

export function Alert({
    tone = 'info',
    title,
    children,
}: {
    tone?: 'info' | 'success' | 'warning' | 'destructive';
    title?: string;
    children: React.ReactNode;
}) {
    const map = {
        info: 'bg-status-info-surface border-status-info/40 text-foreground',
        success: 'bg-status-success-surface border-status-success/40 text-foreground',
        warning: 'bg-status-warning-surface border-status-warning/40 text-foreground',
        destructive: 'bg-status-destructive-surface border-status-destructive/40 text-foreground',
    };
    const Icon =
        tone === 'success'
            ? CheckCircle2
            : tone === 'warning'
              ? AlertTriangle
              : tone === 'destructive'
                ? AlertCircle
                : Info;
    return (
        <div
            role={tone === 'destructive' ? 'alert' : 'status'}
            aria-live="polite"
            className={`flex gap-3 rounded-lg border p-4 text-sm ${map[tone]}`}
        >
            <Icon className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
            <div className="space-y-1">
                {title && <p className="font-semibold">{title}</p>}
                <div>{children}</div>
            </div>
        </div>
    );
}

export function Input({
    className = '',
    ...props
}: React.InputHTMLAttributes<HTMLInputElement>) {
    return (
        <input
            className={`w-full rounded-md border border-border-strong bg-surface px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground ${className}`}
            {...props}
        />
    );
}

export function Textarea({
    className = '',
    ...props
}: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
    return (
        <textarea
            className={`w-full rounded-md border border-border-strong bg-surface px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground ${className}`}
            {...props}
        />
    );
}

export function Select({
    className = '',
    ...props
}: React.SelectHTMLAttributes<HTMLSelectElement>) {
    return (
        <select
            className={`w-full rounded-md border border-border-strong bg-surface px-3 py-2 text-sm text-foreground ${className}`}
            {...props}
        />
    );
}
