import { ALL_PERMISSIONS, type Permission } from '@/lib/permissions/catalog';

/**
 * Separation-of-duties (SoD) rules for organisation custom roles.
 *
 * These rules mirror the structural boundaries of the built-in system roles
 * (`src/lib/permissions/roles.ts`) so custom roles can tailor responsibilities
 * for local council structures without breaking governance safeguards.
 *
 * PRODUCT INVARIANT: no permission in BlakPath lets software determine
 * Aboriginality. Custom roles only combine human governance and workflow keys.
 */

export interface SeparationOfDutiesViolation {
  readonly rule:
    | 'platform-only'
    | 'admin-vs-case-authority'
    | 'intake-vs-finalise-sign'
    | 'applicant-vs-staff'
    | 'mcp-pii-requires-read';
  readonly message: string;
  readonly conflictingPermissions: readonly Permission[];
}

/** Platform-only keys that may never appear on any tenant custom role. */
export const FORBIDDEN_CUSTOM_PERMISSIONS: readonly Permission[] = [
  'break-glass:request',
] as const;

/** Permissions that organisations may include in custom roles. */
export const CUSTOM_ROLE_AVAILABLE_PERMISSIONS: readonly Permission[] = Object.freeze(
  ALL_PERMISSIONS.filter((key) => !FORBIDDEN_CUSTOM_PERMISSIONS.includes(key)),
);

const ADMIN_GOVERNANCE_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'tenant:configure',
  'membership:manage',
  'audit:view',
  'break-glass:approve',
]);

const CASE_SENSITIVE_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'application:read-any',
  'application:read-assigned',
  'application:update-intake',
  'evidence:upload-own',
  'evidence:upload-on-behalf',
  'evidence:read-assigned',
  'evidence:classify',
  'evidence:download',
  'evidence:request',
  'family-link:request',
  'family-link:approve',
  'review:create',
  'review:finalise',
  'meeting:pack-access',
  'decision:propose',
  'decision:vote',
  'decision:finalise',
  'certificate:generate',
  'certificate:sign',
  'certificate:revoke',
  'correspondence:send',
  'report:export',
]);

const CASE_PREPARATION_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'application:create',
  'application:update-intake',
  'application:assign',
  'evidence:upload-on-behalf',
  'evidence:classify',
  'review:finalise',
]);

const FINAL_AUTHORITY_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'decision:finalise',
  'certificate:sign',
  'certificate:revoke',
]);

const APPLICANT_SELF_SERVICE_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'application:read-own',
  'evidence:upload-own',
]);

const STAFF_WIDE_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'application:read-any',
  'application:assign',
  'decision:finalise',
  'certificate:sign',
  'membership:manage',
  'tenant:configure',
  'audit:view',
]);

/**
 * Evaluate a candidate set of permissions for a custom role.
 * Returns an empty list when the combination respects every separation-of-duties rule.
 */
export function evaluateRoleSeparationOfDuties(
  permissions: readonly Permission[],
): SeparationOfDutiesViolation[] {
  const unique = [...new Set(permissions)];
  const set = new Set<Permission>(unique);
  const violations: SeparationOfDutiesViolation[] = [];

  const forbidden = unique.filter((key) => FORBIDDEN_CUSTOM_PERMISSIONS.includes(key));
  if (forbidden.length > 0) {
    violations.push({
      rule: 'platform-only',
      message:
        'Platform-operator capabilities (such as break-glass:request) cannot be granted to an organisation role.',
      conflictingPermissions: forbidden,
    });
  }

  const adminHeld = unique.filter((key) => ADMIN_GOVERNANCE_PERMISSIONS.has(key));
  const caseSensitiveHeld = unique.filter((key) => CASE_SENSITIVE_PERMISSIONS.has(key));
  if (adminHeld.length > 0 && caseSensitiveHeld.length > 0) {
    violations.push({
      rule: 'admin-vs-case-authority',
      message:
        'Organisation administration and audit permissions cannot be combined with applicant evidence, committee decisions, or certificate authority.',
      conflictingPermissions: [...adminHeld, ...caseSensitiveHeld],
    });
  }

  const prepHeld = unique.filter((key) => CASE_PREPARATION_PERMISSIONS.has(key));
  const finalHeld = unique.filter((key) => FINAL_AUTHORITY_PERMISSIONS.has(key));
  if (prepHeld.length > 0 && finalHeld.length > 0) {
    violations.push({
      rule: 'intake-vs-finalise-sign',
      message:
        'Intake and case-preparation permissions cannot be combined with finalising committee decisions or signing/revoking certificates.',
      conflictingPermissions: [...prepHeld, ...finalHeld],
    });
  }

  const applicantHeld = unique.filter((key) =>
    APPLICANT_SELF_SERVICE_PERMISSIONS.has(key),
  );
  const staffWideHeld = unique.filter((key) => STAFF_WIDE_PERMISSIONS.has(key));
  if (applicantHeld.length > 0 && staffWideHeld.length > 0) {
    violations.push({
      rule: 'applicant-vs-staff',
      message:
        'Applicant self-service permissions (application:read-own, evidence:upload-own) cannot be combined with organisation-wide staff or administrative access.',
      conflictingPermissions: [...applicantHeld, ...staffWideHeld],
    });
  }

  if (set.has('mcp:read-pii') && !set.has('mcp:read')) {
    violations.push({
      rule: 'mcp-pii-requires-read',
      message: 'mcp:read-pii requires mcp:read on the same role.',
      conflictingPermissions: ['mcp:read-pii'],
    });
  }

  return violations;
}
