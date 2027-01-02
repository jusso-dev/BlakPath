import { createHmac, randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { describe, expect, it } from 'vitest';
import { TOTP_ACCOUNT_LOCKOUT } from '@/lib/auth/plugins';
import { env } from '@/lib/env';

/**
 * Step-up MFA, TOTP lockout, passkey enforcement, and SSO inactive-organisation
 * checks against migrated PostgreSQL. Skipped unless RUN_INTEGRATION=true.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

const BASE32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';

function decodeBase32(input: string): Uint8Array {
  const clean = input.replace(/=+$/u, '').toUpperCase();
  const bytes: number[] = [];
  let buffer = 0;
  let bits = 0;
  for (const char of clean) {
    const value = BASE32.indexOf(char);
    if (value < 0) throw new Error(`Invalid base32 character: ${char}`);
    buffer = (buffer << 5) | value;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      bytes.push((buffer >> bits) & 0xff);
    }
  }
  return Uint8Array.from(bytes);
}

function totpCode(rawSecret: string, now = Date.now()): string {
  const counter = Math.floor(now / 30_000);
  const counterBytes = Buffer.alloc(8);
  counterBytes.writeBigUInt64BE(BigInt(counter));
  const hmac = createHmac('sha1', Buffer.from(rawSecret, 'utf8'))
    .update(counterBytes)
    .digest();
  const offset = hmac[hmac.length - 1]! & 0x0f;
  const binary =
    ((hmac[offset]! & 0x7f) << 24) |
    ((hmac[offset + 1]! & 0xff) << 16) |
    ((hmac[offset + 2]! & 0xff) << 8) |
    (hmac[offset + 3]! & 0xff);
  return (binary % 1_000_000).toString().padStart(6, '0');
}

function secretFromUri(uri: string): string {
  const encoded = new URL(uri).searchParams.get('secret');
  if (!encoded) throw new Error('TOTP URI is missing a secret');
  return new TextDecoder().decode(decodeBase32(encoded));
}

function wrongCode(good: string): string {
  const next = String((Number(good) + 1) % 1_000_000).padStart(6, '0');
  return next === good ? '111111' : next;
}

type CookieJar = Map<string, string>;
type AuthHandler = { handler: (request: Request) => Promise<Response> };

function applySetCookie(jar: CookieJar, response: Response): void {
  const lines =
    typeof response.headers.getSetCookie === 'function'
      ? response.headers.getSetCookie()
      : [];
  for (const line of lines) {
    const [pair, ...attrs] = line.split(';').map((part) => part.trim());
    if (!pair) continue;
    const splitAt = pair.indexOf('=');
    if (splitAt < 0) continue;
    const name = pair.slice(0, splitAt);
    const value = pair.slice(splitAt + 1);
    const expired = value.length === 0 || attrs.some((attr) => /^max-age=0$/i.test(attr));
    if (expired) jar.delete(name);
    else jar.set(name, value);
  }
}

let ipSequence = 100;
function nextIp(): string {
  ipSequence += 1;
  return `198.51.100.${(ipSequence % 250) + 1}`;
}

async function authRequest(
  auth: AuthHandler,
  path: string,
  options: { method?: 'GET' | 'POST'; body?: unknown; jar: CookieJar },
): Promise<{ status: number; body: Record<string, unknown> | null }> {
  const headers = new Headers({
    origin: env.BETTER_AUTH_URL,
    'cf-connecting-ip': nextIp(),
  });
  const cookie = [...options.jar.entries()]
    .map(([name, value]) => `${name}=${value}`)
    .join('; ');
  if (cookie) headers.set('cookie', cookie);
  let body: string | undefined;
  if (options.body !== undefined) {
    headers.set('content-type', 'application/json');
    body = JSON.stringify(options.body);
  }
  const response = await auth.handler(
    new Request(`${env.BETTER_AUTH_URL}/api/auth${path}`, {
      method: options.method ?? (body === undefined ? 'GET' : 'POST'),
      headers,
      ...(body === undefined ? {} : { body }),
    }),
  );
  applySetCookie(options.jar, response);
  const text = await response.text();
  return {
    status: response.status,
    body: text ? (JSON.parse(text) as Record<string, unknown>) : null,
  };
}

integration('step-up MFA enforcement and SSO organisation status', () => {
  it('enforces verified TOTP, shared lockout, backup code consumption, and passkey-only refusal on /api/auth/step-up', async () => {
    const [{ auth, hashCredentialPassword }, { db, schema }] = await Promise.all([
      import('@/lib/auth'),
      import('@/db/client'),
    ]);

    const suffix = randomUUID().slice(0, 8);
    const password = `StepUp-${suffix}-Aa1!`;
    const passwordHash = await hashCredentialPassword(password);
    const totpUserId = randomUUID();
    const passkeyUserId = randomUUID();
    const totpEmail = `stepup-totp-${suffix}@example.test`;
    const passkeyEmail = `stepup-passkey-${suffix}@example.test`;

    await db.insert(schema.users).values([
      {
        id: totpUserId,
        name: 'Step-Up TOTP User',
        email: totpEmail,
        emailVerified: true,
      },
      {
        id: passkeyUserId,
        name: 'Step-Up Passkey User',
        email: passkeyEmail,
        emailVerified: true,
      },
    ]);
    await db.insert(schema.accounts).values([
      {
        id: randomUUID(),
        userId: totpUserId,
        providerId: 'credential',
        accountId: totpUserId,
        password: passwordHash,
      },
      {
        id: randomUUID(),
        userId: passkeyUserId,
        providerId: 'credential',
        accountId: passkeyUserId,
        password: passwordHash,
      },
    ]);

    try {
      // 1. Start TOTP enrolment (row exists with verified = false).
      const totpJar: CookieJar = new Map();
      const signedIn = await authRequest(auth, '/sign-in/email', {
        jar: totpJar,
        body: { email: totpEmail, password },
      });
      expect(signedIn.status).toBe(200);

      const started = await authRequest(auth, '/two-factor/enable', {
        jar: totpJar,
        body: { password },
      });
      expect(started.status).toBe(200);
      const rawSecret = secretFromUri(started.body?.totpURI as string);
      const backupCodes = started.body?.backupCodes as string[];
      expect(Array.isArray(backupCodes) && backupCodes.length > 0).toBe(true);

      // Unverified TOTP row must NOT block password step-up yet.
      const beforeVerify = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password },
      });
      expect(beforeVerify.status).toBe(200);
      expect(beforeVerify.body).toEqual({ ok: true });

      // 2. Confirm TOTP so verified = true.
      const verified = await authRequest(auth, '/two-factor/verify-totp', {
        jar: totpJar,
        body: { code: totpCode(rawSecret) },
      });
      expect(verified.status).toBe(200);

      // Missing code -> TOTP_REQUIRED.
      const missingCode = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password },
      });
      expect(missingCode.status).toBe(401);
      expect(missingCode.body).toEqual({ ok: false, code: 'TOTP_REQUIRED' });

      // Repeated bad codes increment shared lockout counter and lock the factor.
      for (let i = 0; i < TOTP_ACCOUNT_LOCKOUT.maxFailedAttempts; i += 1) {
        const bad = await authRequest(auth, '/step-up', {
          jar: totpJar,
          body: { password, totpCode: wrongCode(totpCode(rawSecret)) },
        });
        expect(bad.status).toBe(401);
        expect(bad.body).toEqual({ ok: false, code: 'REAUTH_FAILED' });
      }

      const [lockedFactor] = await db
        .select({
          failedVerificationCount: schema.twoFactors.failedVerificationCount,
          lockedUntil: schema.twoFactors.lockedUntil,
        })
        .from(schema.twoFactors)
        .where(eq(schema.twoFactors.userId, totpUserId));
      expect(lockedFactor?.failedVerificationCount).toBe(
        TOTP_ACCOUNT_LOCKOUT.maxFailedAttempts,
      );
      expect(lockedFactor?.lockedUntil).toBeInstanceOf(Date);
      expect((lockedFactor?.lockedUntil?.getTime() ?? 0) - Date.now()).toBeGreaterThan(
        60_000,
      );

      // While locked, even a valid TOTP code is refused with 429.
      const lockedAttempt = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password, totpCode: totpCode(rawSecret) },
      });
      expect(lockedAttempt.status).toBe(429);
      expect(lockedAttempt.body).toEqual({
        ok: false,
        code: 'ACCOUNT_TEMPORARILY_LOCKED',
      });

      // After the lock window elapses, a valid TOTP succeeds and resets the counter.
      await db
        .update(schema.twoFactors)
        .set({ lockedUntil: new Date(Date.now() - 1000) })
        .where(eq(schema.twoFactors.userId, totpUserId));

      const afterExpiry = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password, totpCode: totpCode(rawSecret) },
      });
      expect(afterExpiry.status).toBe(200);
      expect(afterExpiry.body).toEqual({ ok: true });

      const [resetFactor] = await db
        .select({
          failedVerificationCount: schema.twoFactors.failedVerificationCount,
          lockedUntil: schema.twoFactors.lockedUntil,
        })
        .from(schema.twoFactors)
        .where(eq(schema.twoFactors.userId, totpUserId));
      expect(resetFactor).toEqual({ failedVerificationCount: 0, lockedUntil: null });

      // Backup code succeeds once and fails on replay.
      const firstBackup = backupCodes[0]!;
      const usedBackup = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password, backupCode: firstBackup },
      });
      expect(usedBackup.status).toBe(200);

      const replayedBackup = await authRequest(auth, '/step-up', {
        jar: totpJar,
        body: { password, backupCode: firstBackup },
      });
      expect(replayedBackup.status).toBe(401);
      expect(replayedBackup.body).toEqual({ ok: false, code: 'REAUTH_FAILED' });

      // 3. Passkey-only account must NOT pass password-only step-up.
      await db.insert(schema.passkeys).values({
        id: randomUUID(),
        userId: passkeyUserId,
        credentialID: `stepup-passkey-${suffix}`,
        publicKey: 'integration-public-key',
        counter: 0,
      });

      const passkeyJar: CookieJar = new Map();
      const passkeySignIn = await authRequest(auth, '/sign-in/email', {
        jar: passkeyJar,
        body: { email: passkeyEmail, password },
      });
      expect(passkeySignIn.status).toBe(200);

      const beforePasskeyStepUp = await db
        .select({ id: schema.sessions.id })
        .from(schema.sessions)
        .where(eq(schema.sessions.userId, passkeyUserId));
      expect(beforePasskeyStepUp).toHaveLength(1);

      const refused = await authRequest(auth, '/step-up', {
        jar: passkeyJar,
        body: { password },
      });
      expect(refused.status).toBe(401);
      expect(refused.body).toEqual({ ok: false, code: 'PASSKEY_REQUIRED' });

      const afterPasskeyStepUp = await db
        .select({ id: schema.sessions.id })
        .from(schema.sessions)
        .where(eq(schema.sessions.userId, passkeyUserId));
      expect(afterPasskeyStepUp).toEqual(beforePasskeyStepUp);
    } finally {
      await db.delete(schema.users).where(eq(schema.users.id, totpUserId));
      await db.delete(schema.users).where(eq(schema.users.id, passkeyUserId));
    }
  });

  it('denies SSO bindings and active-membership checks for suspended organisations', async () => {
    const [{ db, schema }, ssoSignIn] = await Promise.all([
      import('@/db/client'),
      import('@/domains/sso/sign-in'),
    ]);

    const suffix = randomUUID().slice(0, 8);
    const orgId = randomUUID();
    const userId = randomUUID();
    const bindingId = randomUUID();
    const domain = `suspended-${suffix}.example.au`;

    await db.insert(schema.organisations).values({
      id: orgId,
      legalName: 'Suspended SSO Integration Org',
      slug: `suspended-sso-${suffix}`,
      status: 'suspended',
    });
    await db.insert(schema.users).values({
      id: userId,
      name: 'Suspended Org Member',
      email: `member@${domain}`,
      emailVerified: true,
    });
    await db.insert(schema.memberships).values({
      id: randomUUID(),
      organisationId: orgId,
      userId,
      status: 'active',
    });
    await db.insert(schema.organisationDomains).values({
      id: randomUUID(),
      organisationId: orgId,
      domain,
      verificationToken: `tok-${suffix}`,
      verified: true,
    });
    await db.insert(schema.organisationSsoProviders).values({
      id: bindingId,
      organisationId: orgId,
      providerKey: 'entra',
      issuer: `https://login.microsoftonline.com/${randomUUID()}/v2.0`,
      clientId: 'client-id',
      domain,
      enabled: true,
    });

    try {
      const byEmail = await ssoSignIn.resolveSsoBindingForEmail(
        `member@${domain}`,
        (key) => key === 'entra',
      );
      expect(byEmail).toMatchObject({
        kind: 'denied',
        organisationId: orgId,
        bindingId,
        reason: 'ORGANISATION_INACTIVE',
      });

      const byId = await ssoSignIn.resolveSsoBindingById(
        bindingId,
        (key) => key === 'entra',
      );
      expect(byId).toMatchObject({
        kind: 'denied',
        organisationId: orgId,
        bindingId,
        reason: 'ORGANISATION_INACTIVE',
      });

      await expect(ssoSignIn.hasActiveMembership(userId, orgId)).resolves.toBe(false);
    } finally {
      await db
        .delete(schema.organisationSsoProviders)
        .where(eq(schema.organisationSsoProviders.id, bindingId));
      await db
        .delete(schema.organisationDomains)
        .where(eq(schema.organisationDomains.organisationId, orgId));
      await db
        .delete(schema.memberships)
        .where(eq(schema.memberships.organisationId, orgId));
      await db.delete(schema.organisations).where(eq(schema.organisations.id, orgId));
      await db.delete(schema.users).where(eq(schema.users.id, userId));
    }
  });
});
