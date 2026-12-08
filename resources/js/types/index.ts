export interface SharedUser {
    id: string;
    name: string;
    email: string;
    emailVerified: boolean;
    isPlatformOperator: boolean;
    twoFactorEnabled: boolean;
    hasSecondFactor: boolean;
}

export interface SharedOrgOption {
    id: string;
    legalName: string;
    displayName: string;
    slug: string;
    status: string;
    roles: string[];
}

export interface SharedTenant {
    id: string;
    legalName: string;
    displayName: string;
    slug: string;
    status: string;
    roleSlugs: string[];
    permissions: string[];
    isApplicantOnly: boolean;
    keyLocked: boolean;
}

export interface SharedPageProps {
    name: string;
    appUrl: string;
    status?: string | null;
    error?: string | null;
    auth: {
        user: SharedUser | null;
    };
    tenant: SharedTenant | null;
    organisations: SharedOrgOption[];
    unreadNotifications: number;
    [key: string]: unknown;
}
