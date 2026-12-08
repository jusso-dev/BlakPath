import React from 'react';
import { Link, router, usePage } from '@inertiajs/react';
import {
    Bell,
    CalendarDays,
    ClipboardList,
    Columns3,
    FolderOpen,
    LayoutDashboard,
    LogOut,
    Settings,
    UserCog,
    Users,
} from 'lucide-react';
import { Alert, Button } from '@/components/ui';
import type { SharedPageProps } from '@/types';

export function Wordmark() {
    return (
        <span className="text-lg font-bold tracking-tight text-foreground">
            <span className="text-primary">Blak</span>Path
        </span>
    );
}

function FlashBanner() {
    const { status, error } = usePage<SharedPageProps>().props;
    if (!status && !error) return null;
    return (
        <div className="mb-6 space-y-2">
            {status && <Alert tone="success">{status}</Alert>}
            {error && <Alert tone="destructive">{error}</Alert>}
        </div>
    );
}

export function PublicLayout({ children }: { children: React.ReactNode }) {
    return (
        <div className="flex min-h-screen flex-col bg-background text-foreground">
            <header className="border-b border-border bg-surface">
                <div className="mx-auto flex max-w-6xl items-center justify-between px-4 py-4">
                    <Link href="/" className="no-underline">
                        <Wordmark />
                    </Link>
                    <nav aria-label="Public navigation" className="flex flex-wrap items-center gap-4 text-sm font-medium">
                        <Link href="/organisations" className="text-foreground hover:text-primary">
                            Find an organisation
                        </Link>
                        <Link href="/verify" className="text-foreground hover:text-primary">
                            Verify a certificate
                        </Link>
                        <Link
                            href="/sign-in"
                            className="rounded-md bg-primary px-3.5 py-2 text-primary-foreground hover:bg-primary-hover"
                        >
                            Sign in
                        </Link>
                    </nav>
                </div>
            </header>
            <main id="main-content" className="mx-auto w-full max-w-6xl flex-1 px-4 py-8">
                <FlashBanner />
                {children}
            </main>
            <footer className="border-t border-border bg-surface-muted">
                <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-4 px-4 py-6 text-sm text-muted-foreground">
                    <p>BlakPath — The software facilitates. Community decides.</p>
                    <div className="flex flex-wrap gap-4">
                        <Link href="/accessibility" className="hover:text-foreground">Accessibility</Link>
                        <Link href="/privacy" className="hover:text-foreground">Privacy</Link>
                        <Link href="/key-custody" className="hover:text-foreground">Key custody</Link>
                        <Link href="/support" className="hover:text-foreground">Support</Link>
                        <Link href="/organisations" className="hover:text-foreground">Organisations</Link>
                        <Link href="/verify" className="hover:text-foreground">Verify</Link>
                    </div>
                </div>
            </footer>
        </div>
    );
}

export function AuthLayout({ children }: { children: React.ReactNode }) {
    return (
        <div className="flex min-h-screen flex-col items-center justify-center bg-surface-muted px-4 py-12">
            <div className="mb-6">
                <Link href="/" className="no-underline">
                    <Wordmark />
                </Link>
            </div>
            <main id="main-content" className="w-full max-w-md rounded-xl border border-border bg-surface p-6 shadow-sm">
                <FlashBanner />
                {children}
            </main>
        </div>
    );
}

export function ApplicantLayout({ children }: { children: React.ReactNode }) {
    const { tenant, organisations } = usePage<SharedPageProps>().props;
    return (
        <div className="min-h-screen bg-background text-foreground">
            <header className="border-b border-border bg-surface">
                <div className="mx-auto flex max-w-3xl flex-wrap items-center justify-between gap-4 px-4 py-4">
                    <div className="flex items-center gap-3">
                        <Wordmark />
                        {tenant && <span className="text-sm text-muted-foreground">{tenant.displayName}</span>}
                    </div>
                    <div className="flex items-center gap-3 text-sm">
                        <nav aria-label="Your application">
                            <Link href="/portal" className="font-medium text-foreground hover:text-primary">
                                Your applications
                            </Link>
                        </nav>
                        {organisations.length > 1 && (
                            <Link href="/select-organisation?choose=1" className="text-muted-foreground hover:text-foreground">
                                Choose another organisation
                            </Link>
                        )}
                        <Button variant="ghost" onClick={() => router.post('/logout')}>
                            <LogOut className="h-4 w-4" aria-hidden="true" />
                            Sign out
                        </Button>
                    </div>
                </div>
            </header>
            <main id="main-content" className="mx-auto max-w-3xl px-4 py-8">
                <FlashBanner />
                {children}
            </main>
        </div>
    );
}

const TOOL_LINKS: { href: string; label: string; anyOf: string[] }[] = [
    { href: '/reports', label: 'Reports', anyOf: ['report:view', 'report:export'] },
    { href: '/imports', label: 'Imports', anyOf: ['application:create'] },
    {
        href: '/consents',
        label: 'Consents',
        anyOf: ['application:create', 'application:update-intake', 'application:assign', 'application:read-any', 'application:read-assigned'],
    },
    { href: '/representatives', label: 'Representatives', anyOf: ['application:update-intake', 'application:assign'] },
    { href: '/settings/api-keys', label: 'API keys', anyOf: ['tenant:configure'] },
    { href: '/settings/webhooks', label: 'Webhooks', anyOf: ['tenant:configure'] },
    { href: '/settings/sso', label: 'Single sign-on', anyOf: ['tenant:configure'] },
    { href: '/settings/retention', label: 'Retention', anyOf: ['retention:manage'] },
    { href: '/audit', label: 'Audit trail', anyOf: ['audit:view'] },
    { href: '/settings/break-glass', label: 'Break-glass', anyOf: ['break-glass:approve'] },
];

export function StaffLayout({ children }: { children: React.ReactNode }) {
    const { tenant, organisations, unreadNotifications, auth } = usePage<SharedPageProps>().props;
    const perms = new Set(tenant?.permissions ?? []);
    const visibleTools = TOOL_LINKS.filter((t) => t.anyOf.some((p) => perms.has(p)));

    const handleSwitchOrg = (orgId: string) => {
        router.post('/select-organisation', { organisation_id: orgId });
    };

    return (
        <div className="min-h-screen bg-background text-foreground">
            <header className="border-b border-border bg-surface">
                <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-4 px-4 py-3">
                    <div className="flex items-center gap-4">
                        <Link href="/dashboard" className="no-underline">
                            <Wordmark />
                        </Link>
                        {organisations.length > 1 && tenant ? (
                            <label className="flex items-center gap-2 text-xs text-muted-foreground">
                                <span className="sr-only">Switch organisation</span>
                                <select
                                    aria-label="Active organisation"
                                    value={tenant.id}
                                    onChange={(e) => handleSwitchOrg(e.target.value)}
                                    className="rounded-md border border-border-strong bg-surface px-2 py-1 text-sm text-foreground"
                                >
                                    {organisations.map((o) => (
                                        <option key={o.id} value={o.id}>
                                            {o.displayName}
                                        </option>
                                    ))}
                                </select>
                            </label>
                        ) : (
                            tenant && <span className="text-sm font-medium text-muted-foreground">{tenant.displayName}</span>
                        )}
                    </div>

                    <nav aria-label="Primary navigation" className="flex flex-wrap items-center gap-1 text-sm font-medium">
                        <NavItem href="/dashboard" icon={LayoutDashboard} label="Dashboard" />
                        <NavItem href="/applications" icon={FolderOpen} label="Applications" />
                        <NavItem href="/clients" icon={Users} label="Clients" />
                        <NavItem href="/board" icon={Columns3} label="Board" />
                        <NavItem href="/meetings" icon={CalendarDays} label="Meetings" />
                        <NavItem href="/forms" icon={ClipboardList} label="Forms" />
                        <NavItem href="/settings/teams" icon={UserCog} label="Teams" />
                        <NavItem href="/settings/security" icon={Settings} label="Settings" />
                    </nav>

                    <div className="flex items-center gap-2">
                        <Link
                            href="/notifications"
                            aria-label="Notifications"
                            className="relative rounded-md p-2 text-foreground hover:bg-surface-muted"
                        >
                            <Bell className="h-4 w-4" aria-hidden="true" />
                            {unreadNotifications > 0 && (
                                <span className="absolute -right-0.5 -top-0.5 rounded-full bg-primary px-1.5 text-[10px] font-bold text-primary-foreground">
                                    {unreadNotifications}
                                </span>
                            )}
                        </Link>
                        <span className="hidden text-xs text-muted-foreground sm:inline">{auth.user?.name}</span>
                        <Button variant="ghost" onClick={() => router.post('/logout')}>
                            <LogOut className="h-4 w-4" aria-hidden="true" />
                            Sign out
                        </Button>
                    </div>
                </div>

                {visibleTools.length > 0 && (
                    <div className="border-t border-border bg-surface-muted/70">
                        <nav
                            aria-label="Organisation tools"
                            className="mx-auto flex max-w-7xl flex-wrap items-center gap-4 px-4 py-2 text-xs font-medium text-muted-foreground"
                        >
                            {visibleTools.map((tool) => (
                                <Link key={tool.href} href={tool.href} className="hover:text-primary">
                                    {tool.label}
                                </Link>
                            ))}
                        </nav>
                    </div>
                )}
            </header>

            <main id="main-content" className="mx-auto max-w-7xl px-4 py-8">
                <FlashBanner />
                {children}
            </main>
        </div>
    );
}

function NavItem({
    href,
    icon: Icon,
    label,
}: {
    href: string;
    icon: React.ComponentType<{ className?: string }>;
    label: string;
}) {
    const current = typeof window !== 'undefined' ? window.location.pathname : '';
    const active = current === href || current.startsWith(`${href}/`);
    return (
        <Link
            href={href}
            className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 transition-colors ${
                active ? 'bg-surface-muted text-primary' : 'text-foreground hover:bg-surface-muted'
            }`}
        >
            <Icon className="h-4 w-4" aria-hidden="true" />
            {label}
        </Link>
    );
}
