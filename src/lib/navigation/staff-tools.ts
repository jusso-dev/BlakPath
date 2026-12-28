import { CONSENT_READ_PERMISSIONS } from '@/domains/consent/permissions';
import { REPRESENTATIVE_LIST_PERMISSIONS } from '@/domains/representatives/permissions';
import { RIGHTS_REQUEST_PERMISSIONS } from '@/domains/rights-requests/permissions';
import type { Permission } from '@/lib/permissions/catalog';

/**
 * Staff screens for work that used to be API-only.
 *
 * A link is shown only when the person holds at least one of `anyOf`. The
 * same lists gate the pages, so a hidden tool cannot be opened by guessing
 * the address.
 */

export interface StaffToolLink {
  href: string;
  label: string;
  anyOf: readonly Permission[];
}

/**
 * The main menu. Each list is what the page itself asks for, so nobody is offered
 * a page that will refuse them. `tests/integration/staff-menu.test.ts` opens
 * every one as every built-in role to keep the two the same.
 */
export const PRIMARY_LINKS = [
  {
    href: '/dashboard',
    label: 'Dashboard',
    anyOf: ['report:view', 'application:read-any'],
  },
  {
    href: '/applications',
    label: 'Applications',
    anyOf: ['application:read-any', 'application:read-assigned'],
  },
  {
    href: '/clients',
    label: 'Clients',
    anyOf: ['client:read-any', 'client:read-assigned'],
  },
  {
    href: '/board',
    label: 'Board',
    anyOf: ['application:read-any', 'application:read-assigned'],
  },
  {
    href: '/meetings',
    label: 'Meetings',
    anyOf: [
      'meeting:pack-access',
      'meeting:create',
      'meeting:agenda-manage',
      'calendar:read-any',
    ],
  },
  {
    href: '/forms',
    label: 'Forms',
    anyOf: ['application:read-any', 'application:update-intake'],
  },
  {
    href: '/settings/teams',
    label: 'Teams',
    anyOf: ['team:manage', 'membership:manage'],
  },
] as const satisfies readonly StaffToolLink[];

/** Everyone has their own account security, so this is always in the menu. */
const SETTINGS_LINK = { href: '/settings/security', label: 'Settings' } as const;

/** Buttons on the Settings page for what an administrator looks after. */
export const SETTINGS_LINKS = [
  {
    href: '/settings/people',
    label: 'Manage people and access',
    anyOf: ['membership:manage'],
  },
  {
    href: '/settings/organisation',
    label: 'Organisation settings',
    anyOf: ['tenant:configure'],
  },
  {
    href: '/settings/encryption-keys',
    label: 'Encryption keys',
    anyOf: ['tenant:configure'],
  },
  {
    href: '/settings/correspondence',
    label: 'Letter templates',
    anyOf: ['correspondence:manage-templates'],
  },
  {
    href: '/settings/certificate',
    label: 'Certificate template',
    anyOf: ['tenant:configure'],
  },
] as const satisfies readonly StaffToolLink[];

export const STAFF_TOOL_LINKS = [
  {
    href: '/reports',
    label: 'Reports',
    anyOf: ['report:view', 'report:export'],
  },
  {
    href: '/imports',
    label: 'Imports',
    anyOf: ['application:create'],
  },
  {
    href: '/consents',
    label: 'Consents',
    anyOf: CONSENT_READ_PERMISSIONS,
  },
  {
    href: '/representatives',
    label: 'Representatives',
    anyOf: REPRESENTATIVE_LIST_PERMISSIONS,
  },
  {
    href: '/rights-requests',
    label: 'Rights requests',
    anyOf: RIGHTS_REQUEST_PERMISSIONS,
  },
  {
    href: '/settings/api-keys',
    label: 'API keys',
    anyOf: ['tenant:configure'],
  },
  {
    href: '/settings/webhooks',
    label: 'Webhooks',
    anyOf: ['tenant:configure'],
  },
  {
    href: '/settings/sso',
    label: 'Single sign-on',
    anyOf: ['tenant:configure'],
  },
  {
    href: '/settings/retention',
    label: 'Retention',
    anyOf: ['retention:manage'],
  },
  {
    href: '/audit',
    label: 'Audit trail',
    anyOf: ['audit:view'],
  },
  {
    href: '/settings/break-glass',
    label: 'Break-glass',
    anyOf: ['break-glass:approve'],
  },
] as const satisfies readonly StaffToolLink[];

/** The links a person with these permissions can open. */
export function visibleLinks(
  links: readonly StaffToolLink[],
  permissions: ReadonlySet<string>,
): readonly StaffToolLink[] {
  return links.filter((link) => link.anyOf.some((key) => permissions.has(key)));
}

export function visibleStaffTools(
  permissions: ReadonlySet<string>,
): readonly StaffToolLink[] {
  return visibleLinks(STAFF_TOOL_LINKS, permissions);
}

export interface MenuLink {
  href: string;
  label: string;
}

/** Everything in the staff header, for one person. */
export function staffMenu(permissions: ReadonlySet<string>): {
  primary: MenuLink[];
  tools: MenuLink[];
} {
  const plain = ({ href, label }: MenuLink) => ({ href, label });
  return {
    primary: [...visibleLinks(PRIMARY_LINKS, permissions).map(plain), SETTINGS_LINK],
    tools: visibleStaffTools(permissions).map(plain),
  };
}

/** Where a member of staff starts: the first page in their menu. */
export function staffHome(permissions: ReadonlySet<string>): string {
  return visibleLinks(PRIMARY_LINKS, permissions)[0]?.href ?? SETTINGS_LINK.href;
}

export function canOpenStaffTool(
  permissions: ReadonlySet<string>,
  href: string,
): boolean {
  const link = STAFF_TOOL_LINKS.find((item) => item.href === href);
  if (!link) return false;
  return link.anyOf.some((key) => permissions.has(key));
}
