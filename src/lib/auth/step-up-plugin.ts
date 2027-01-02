import { APIError, createAuthEndpoint, sessionMiddleware } from 'better-auth/api';
import { deleteSessionCookie, setSessionCookie } from 'better-auth/cookies';
import { symmetricDecrypt, symmetricEncrypt } from 'better-auth/crypto';
import { and, eq, isNull, lte, or, sql } from 'drizzle-orm';
import { z } from 'zod';
import { db } from '@/db/client';
import { passkeys, twoFactors } from '@/db/schema';
import { recordPlatformAudit } from '@/domains/audit/service';
import { logger } from '@/lib/observability/logger';
import { TOTP_ACCOUNT_LOCKOUT } from './plugins';
import { enforceStaffSessionLifetime } from './staff-session';
import { matchBackupCode, totpMatches } from './totp';

type AuthEndpointContext = Parameters<typeof setSessionCookie>[0];

/**
 * Password (and authenticator, when enrolled) re-authentication.
 *
 * This does not call email sign-in. That path deletes the current session
 * cookie when a second factor is enrolled. Factors are checked first; the
 * existing session is removed only after a new one is minted and its cookie
 * is set.
 *
 * A passkey uses the browser WebAuthn flow plus the prepare/complete routes,
 * which restore the active organisation for the same user. Users who have a
 * passkey enrolled without a verified authenticator app must use that passkey
 * and cannot bypass MFA with a password alone.
 */

const bodySchema = z.object({
  password: z.string().min(1).max(256),
  totpCode: z.string().max(12).optional(),
  backupCode: z.string().max(32).optional(),
});

interface AuthSession {
  session: {
    id: string;
    token: string;
    createdAt: Date | string;
    updatedAt?: Date | string;
    activeOrganisationId?: string | null;
  };
  user: { id: string };
}

interface CredentialAccount {
  providerId?: string;
  password?: string | null;
}

interface TwoFactorRow {
  id: string;
  secret: string;
  backupCodes: string;
  failedVerificationCount: number;
  lockedUntil: Date | null;
}

interface SessionAdapter {
  createSession: (
    userId: string,
    dontRememberMe?: boolean,
    override?: Record<string, unknown>,
    overrideAll?: boolean,
  ) => Promise<{ id: string; token: string } | null>;
  deleteSession: (token: string) => Promise<void>;
  findAccounts: (userId: string) => Promise<CredentialAccount[]>;
}

function asDate(value: Date | string | undefined, fallback: Date): Date {
  if (value == null) return fallback;
  const date = value instanceof Date ? value : new Date(value);
  return Number.isFinite(date.getTime()) ? date : fallback;
}

async function readBackupCodes(
  stored: string,
  key: Parameters<typeof symmetricDecrypt>[0]['key'],
): Promise<string[] | null> {
  const candidates: string[] = [];
  try {
    candidates.push(await symmetricDecrypt({ key, data: stored }));
  } catch {
    candidates.push(stored);
  }
  for (const candidate of candidates) {
    try {
      const parsed: unknown = JSON.parse(candidate);
      if (Array.isArray(parsed) && parsed.every((code) => typeof code === 'string')) {
        return parsed;
      }
    } catch {
      // Try the next representation.
    }
  }
  return null;
}

async function consumeBackupCode(
  row: TwoFactorRow,
  provided: string,
  key: Parameters<typeof symmetricEncrypt>[0]['key'],
  now: Date,
): Promise<'matched' | 'not_matched' | 'locked'> {
  const codes = await readBackupCodes(row.backupCodes, key);
  if (!codes) return 'not_matched';
  const index = matchBackupCode(codes, provided.trim());
  if (index < 0) return 'not_matched';
  const remaining = codes.filter((_, i) => i !== index);
  const backupCodes = await symmetricEncrypt({
    key,
    data: JSON.stringify(remaining),
  });
  const [updated] = await db
    .update(twoFactors)
    .set({
      backupCodes,
      failedVerificationCount: 0,
      lockedUntil: null,
    })
    .where(
      and(
        eq(twoFactors.id, row.id),
        eq(twoFactors.backupCodes, row.backupCodes),
        or(isNull(twoFactors.lockedUntil), lte(twoFactors.lockedUntil, now)),
      ),
    )
    .returning({ id: twoFactors.id });
  if (updated) return 'matched';
  const [latest] = await db
    .select({ lockedUntil: twoFactors.lockedUntil })
    .from(twoFactors)
    .where(eq(twoFactors.id, row.id))
    .limit(1);
  if (latest?.lockedUntil && latest.lockedUntil.getTime() > now.getTime()) {
    return 'locked';
  }
  return 'not_matched';
}

async function resetTwoFactorLockout(id: string, now: Date): Promise<boolean> {
  const [updated] = await db
    .update(twoFactors)
    .set({ failedVerificationCount: 0, lockedUntil: null })
    .where(
      and(
        eq(twoFactors.id, id),
        or(isNull(twoFactors.lockedUntil), lte(twoFactors.lockedUntil, now)),
      ),
    )
    .returning({ id: twoFactors.id });
  return Boolean(updated);
}

/**
 * Increment the shared second-factor failure counter on the `two_factors` row
 * and lock the factor when `TOTP_ACCOUNT_LOCKOUT.maxFailedAttempts` is reached.
 * Returns true if the row was already locked before this attempt.
 */
async function recordTwoFactorFailure(id: string, now: Date): Promise<boolean> {
  const nowIso = now.toISOString();
  const lockUntilIso = new Date(
    now.getTime() + TOTP_ACCOUNT_LOCKOUT.durationSeconds * 1000,
  ).toISOString();
  const maxAttempts = TOTP_ACCOUNT_LOCKOUT.maxFailedAttempts;
  const nextCount = sql<number>`CASE WHEN ${twoFactors.lockedUntil} IS NOT NULL AND ${twoFactors.lockedUntil} <= ${nowIso}::timestamptz THEN 1 ELSE ${twoFactors.failedVerificationCount} + 1 END`;
  const [updated] = await db
    .update(twoFactors)
    .set({
      failedVerificationCount: nextCount,
      lockedUntil: sql<Date | null>`CASE WHEN (${nextCount}) >= ${maxAttempts}::integer THEN ${lockUntilIso}::timestamptz ELSE NULL::timestamptz END`,
    })
    .where(
      and(
        eq(twoFactors.id, id),
        or(isNull(twoFactors.lockedUntil), lte(twoFactors.lockedUntil, now)),
      ),
    )
    .returning({ id: twoFactors.id });
  return !updated;
}

type StepUpErrorCode =
  | 'REAUTH_FAILED'
  | 'TOTP_REQUIRED'
  | 'PASSKEY_REQUIRED'
  | 'ACCOUNT_TEMPORARILY_LOCKED'
  | 'SESSION_EXPIRED';

type StepUpErrorBody = { ok: false; code: StepUpErrorCode };

function failResponse(
  ctx: {
    setStatus: (status: 401 | 429) => void;
    json: (body: StepUpErrorBody) => Promise<StepUpErrorBody>;
  },
  code: StepUpErrorCode,
  status: 401 | 429 = 401,
) {
  ctx.setStatus(status);
  return ctx.json({ ok: false, code });
}

export const stepUp = () => {
  return {
    id: 'step-up',
    endpoints: {
      stepUp: createAuthEndpoint(
        '/step-up',
        {
          method: 'POST',
          body: bodySchema,
          use: [sessionMiddleware],
        },
        async (ctx) => {
          const current = ctx.context.session as AuthSession | null;
          if (!current?.user?.id || !current.session?.token) {
            throw APIError.from('UNAUTHORIZED', {
              message: 'Unauthorized',
              code: 'UNAUTHORIZED',
            });
          }

          const organisationId = current.session.activeOrganisationId ?? null;
          if (organisationId) {
            const createdAt = asDate(current.session.createdAt, new Date(Number.NaN));
            const lifetime = await enforceStaffSessionLifetime({
              sessionId: current.session.id,
              organisationId,
              createdAt,
              lastActivityAt: asDate(current.session.updatedAt, createdAt),
            });
            if (lifetime === 'expired') {
              deleteSessionCookie(ctx as AuthEndpointContext);
              return failResponse(ctx, 'SESSION_EXPIRED', 401);
            }
          }

          const accounts = ctx.context.internalAdapter as unknown as SessionAdapter;
          const found = await accounts.findAccounts(current.user.id);
          const credential = found.find((account) => account.providerId === 'credential');
          const passwordApi = ctx.context.password;
          let passwordOk = false;
          try {
            if (!credential?.password) {
              await passwordApi.hash(ctx.body.password);
            } else {
              passwordOk = await passwordApi.verify({
                hash: credential.password,
                password: ctx.body.password,
              });
            }
          } catch {
            passwordOk = false;
          }
          if (!passwordOk) {
            await audit(current, 'failure');
            return failResponse(ctx, 'REAUTH_FAILED', 401);
          }

          const [twoFactor] = await db
            .select({
              id: twoFactors.id,
              secret: twoFactors.secret,
              backupCodes: twoFactors.backupCodes,
              failedVerificationCount: twoFactors.failedVerificationCount,
              lockedUntil: twoFactors.lockedUntil,
            })
            .from(twoFactors)
            .where(
              and(eq(twoFactors.userId, current.user.id), eq(twoFactors.verified, true)),
            )
            .limit(1);

          if (twoFactor) {
            const now = new Date();
            if (
              twoFactor.lockedUntil &&
              twoFactor.lockedUntil.getTime() > now.getTime()
            ) {
              await audit(current, 'failure');
              return failResponse(ctx, 'ACCOUNT_TEMPORARILY_LOCKED', 429);
            }

            const totpCode = ctx.body.totpCode?.trim();
            const backupCode = ctx.body.backupCode?.trim();
            if (!totpCode && !backupCode) {
              return failResponse(ctx, 'TOTP_REQUIRED', 401);
            }
            let factorOk = false;
            let lockedConcurrently = false;
            if (totpCode) {
              try {
                const secret = await symmetricDecrypt({
                  key: ctx.context.secretConfig,
                  data: twoFactor.secret,
                });
                if (totpMatches(secret, totpCode, now.getTime())) {
                  if (await resetTwoFactorLockout(twoFactor.id, now)) {
                    factorOk = true;
                  } else {
                    lockedConcurrently = true;
                  }
                }
              } catch {
                factorOk = false;
              }
            }
            if (!factorOk && !lockedConcurrently && backupCode) {
              const result = await consumeBackupCode(
                twoFactor,
                backupCode,
                ctx.context.secretConfig,
                now,
              );
              if (result === 'matched') factorOk = true;
              if (result === 'locked') lockedConcurrently = true;
            }
            if (lockedConcurrently) {
              await audit(current, 'failure');
              return failResponse(ctx, 'ACCOUNT_TEMPORARILY_LOCKED', 429);
            }
            if (!factorOk) {
              const alreadyLocked = await recordTwoFactorFailure(twoFactor.id, now);
              await audit(current, 'failure');
              if (alreadyLocked) {
                return failResponse(ctx, 'ACCOUNT_TEMPORARILY_LOCKED', 429);
              }
              return failResponse(ctx, 'REAUTH_FAILED', 401);
            }
          } else {
            const [enrolledPasskey] = await db
              .select({ id: passkeys.id })
              .from(passkeys)
              .where(eq(passkeys.userId, current.user.id))
              .limit(1);
            if (enrolledPasskey) {
              return failResponse(ctx, 'PASSKEY_REQUIRED', 401);
            }
          }

          const override: Record<string, unknown> = { lastAuthenticatedAt: new Date() };
          if (organisationId) override.activeOrganisationId = organisationId;
          let minted: { id: string; token: string } | null = null;
          try {
            minted = await accounts.createSession(current.user.id, false, override, true);
            if (!minted) throw new Error('session was not created');
            await setSessionCookie(
              ctx as AuthEndpointContext,
              {
                session: minted,
                user: current.user,
              } as Parameters<typeof setSessionCookie>[1],
              false,
            );
            await accounts.deleteSession(current.session.token);
          } catch (error) {
            ctx.context.logger.error('step-up session mint failed', error);
            if (minted?.token) {
              await accounts.deleteSession(minted.token).catch(() => undefined);
            }
            return failResponse(ctx, 'REAUTH_FAILED', 401);
          }

          await audit(current, 'success', minted.id);
          return ctx.json({ ok: true });
        },
      ),
    },
    rateLimit: [
      {
        pathMatcher(path: string) {
          return path === '/step-up';
        },
        window: 60,
        max: 5,
      },
    ],
  };
};

async function audit(
  current: AuthSession,
  result: 'success' | 'failure',
  sessionId?: string,
): Promise<void> {
  await recordPlatformAudit({
    action: result === 'success' ? 'auth.step_up_verified' : 'auth.step_up_failed',
    resourceType: 'session',
    resourceId: sessionId ?? current.session.id,
    result,
    actorUserId: current.user.id,
    sessionId: sessionId ?? current.session.id,
  }).catch((error: unknown) => {
    logger.error({ err: error }, 'step-up audit failed');
  });
}
