import { requirePermission, subjectFromContext } from '@/lib/permissions/check';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  getOrganisationKey,
  OrganisationKeyAlreadyActiveError,
  registerOrganisationKey,
  resetOrganisationKeyForValidation,
  toPublicOrganisationKey,
  type KeyCustodyMode,
  validateOrganisationKey,
  type PublicOrganisationKey,
} from './service';

export interface SubmitOrganisationKeyInput {
  readonly kmsKeyArn: string;
  readonly custodyMode: KeyCustodyMode;
}

/** Current key for the signed-in admin. Null when none is registered. */
export async function getCurrentOrganisationKey(): Promise<PublicOrganisationKey | null> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'tenant:configure');
  const row = await getOrganisationKey(ctx.organisationId);
  return row ? toPublicOrganisationKey(row) : null;
}

/**
 * Register a CMK ARN and run the handshake during initial onboarding. The
 * caller has already stepped up. The key stays unusable until both the round
 * trip and the wrong-context negative test succeed.
 *
 * Once a key has passed validation (or entered any live or custody-locked
 * state), changing ARNs must go through key replacement (`rotateOrganisationKey`
 * + re-wrap) rather than overwriting the active ARN in place.
 */
export async function submitOrganisationKey(
  input: SubmitOrganisationKeyInput,
): Promise<PublicOrganisationKey> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'tenant:configure');
  const existing = await getOrganisationKey(ctx.organisationId);
  if (existing) {
    if (
      existing.status !== 'pending_validation' ||
      existing.validationStatus === 'passed' ||
      existing.previousKmsKeyArn !== null
    ) {
      throw new OrganisationKeyAlreadyActiveError();
    }
    await resetOrganisationKeyForValidation({
      organisationId: ctx.organisationId,
      custodyMode: input.custodyMode,
      kmsKeyArn: input.kmsKeyArn,
    });
  } else {
    await registerOrganisationKey({
      organisationId: ctx.organisationId,
      custodyMode: input.custodyMode,
      kmsKeyArn: input.kmsKeyArn,
    });
  }

  const row = await validateOrganisationKey(ctx.organisationId, input.kmsKeyArn);
  return toPublicOrganisationKey(row);
}
