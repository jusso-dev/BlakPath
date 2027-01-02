import { useCallback, useEffect, useState } from 'react';

/**
 * Fetch-based browser authentication client for BlakPath's Go `/api/auth/*` API.
 *
 * SECURITY INTENT
 * ---------------
 * This runs in the browser and carries NO secrets. Authentication state lives
 * in httpOnly cookies the client cannot read, and every privileged decision is
 * re-made and audited on the server. All requests are strictly same-origin.
 *
 * WebAuthn base64url <-> ArrayBuffer conversions use pure browser APIs with
 * zero external dependencies.
 */

export interface AuthUser {
  id: string;
  email: string;
  name: string;
  emailVerified: boolean;
  image?: string | null | undefined;
  twoFactorEnabled?: boolean | null | undefined;
  isPlatformOperator?: boolean | undefined;
  createdAt?: string | undefined;
  updatedAt?: string | undefined;
}

export interface AuthSession {
  id: string;
  userId: string;
  expiresAt: string;
  activeOrganisationId?: string | null | undefined;
  ipAddress?: string | null | undefined;
  userAgent?: string | null | undefined;
}

export interface SessionData {
  user: AuthUser;
  session: AuthSession;
}

export interface AuthError {
  code?: string | undefined;
  message: string;
  status?: number | undefined;
}

export interface AuthResult<T> {
  data: T | null;
  error: AuthError | null;
}

export interface UserPasskey {
  id: string;
  name?: string | undefined;
  credentialID?: string | undefined;
  deviceType?: string | undefined;
  backedUp?: boolean | undefined;
  transports?: string | undefined;
  createdAt: string;
}

/* -------------------------------------------------------------------------- */
/* Pure WebAuthn base64url <-> ArrayBuffer helpers (zero dependencies)        */
/* -------------------------------------------------------------------------- */

export function base64UrlToUint8Array(base64url: string): Uint8Array<ArrayBuffer> {
  const padded = base64url
    .replace(/-/g, '+')
    .replace(/_/g, '/')
    .padEnd(Math.ceil(base64url.length / 4) * 4, '=');
  const binary = atob(padded);
  const buffer = new ArrayBuffer(binary.length);
  const bytes = new Uint8Array(buffer);
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

export function arrayBufferToBase64Url(input: ArrayBuffer | Uint8Array): string {
  const bytes = input instanceof Uint8Array ? input : new Uint8Array(input);
  let binary = '';
  for (let i = 0; i < bytes.byteLength; i += 1) {
    binary += String.fromCharCode(bytes[i]!);
  }
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

/* -------------------------------------------------------------------------- */
/* Core JSON transport                                                        */
/* -------------------------------------------------------------------------- */

function buildAuthUrl(path: string, query?: Record<string, string | undefined>): string {
  const normalized = path.startsWith('/api/auth')
    ? path
    : `/api/auth${path.startsWith('/') ? path : `/${path}`}`;
  if (!query) return normalized;
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value.length > 0) params.set(key, value);
  }
  const qs = params.toString();
  return qs ? `${normalized}?${qs}` : normalized;
}

async function authFetch<T>(
  path: string,
  options?: {
    method?: string;
    body?: unknown;
    query?: Record<string, string | undefined>;
  },
): Promise<AuthResult<T>> {
  const method = options?.method ?? 'GET';
  const url = buildAuthUrl(path, options?.query);
  const headers: Record<string, string> = { Accept: 'application/json' };
  let body: string | undefined;

  if (options?.body !== undefined) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(options.body);
  } else if (method !== 'GET' && method !== 'HEAD') {
    // Always send JSON content type on mutations to satisfy CSRF/cookie-mutation guards.
    headers['Content-Type'] = 'application/json';
    body = '{}';
  }

  try {
    const response = await fetch(url, {
      method,
      credentials: 'same-origin',
      headers,
      body,
    });

    const text = await response.text();
    let parsed: unknown = null;
    if (text.length > 0) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = null;
      }
    }

    if (!response.ok) {
      const errObj =
        parsed && typeof parsed === 'object'
          ? (parsed as { code?: unknown; message?: unknown; error?: unknown })
          : null;
      const message =
        (typeof errObj?.message === 'string' && errObj.message) ||
        (typeof errObj?.error === 'string' && errObj.error) ||
        `Request failed (${response.status})`;
      const code = typeof errObj?.code === 'string' ? errObj.code : undefined;
      return {
        data: null,
        error: { code, message, status: response.status },
      };
    }

    return { data: parsed as T, error: null };
  } catch (err) {
    return {
      data: null,
      error: {
        code: 'NETWORK_ERROR',
        message:
          err instanceof Error
            ? err.message
            : 'We could not reach the authentication service.',
      },
    };
  }
}

/* -------------------------------------------------------------------------- */
/* Session subscription so mutations refresh mounted `useSession()` hooks     */
/* -------------------------------------------------------------------------- */

const sessionListeners = new Set<() => void>();

function notifySessionChange(): void {
  for (const listener of sessionListeners) {
    listener();
  }
}

export async function getSession(): Promise<AuthResult<SessionData | null>> {
  const result = await authFetch<SessionData | null>('/get-session', { method: 'GET' });
  if (result.error) return result;
  const payload = result.data;
  if (!payload || !payload.user || !payload.session) {
    return { data: null, error: null };
  }
  return { data: payload, error: null };
}

export function useSession(): {
  data: SessionData | null;
  isPending: boolean;
  error: AuthError | null;
  refetch: () => Promise<void>;
} {
  const [data, setData] = useState<SessionData | null>(null);
  const [isPending, setIsPending] = useState(true);
  const [error, setError] = useState<AuthError | null>(null);

  const refetch = useCallback(async () => {
    setIsPending(true);
    const result = await getSession();
    setData(result.data);
    setError(result.error);
    setIsPending(false);
  }, []);

  useEffect(() => {
    let active = true;
    const load = () => {
      void getSession().then((result) => {
        if (!active) return;
        setData(result.data);
        setError(result.error);
        setIsPending(false);
      });
    };
    load();
    sessionListeners.add(load);
    return () => {
      active = false;
      sessionListeners.delete(load);
    };
  }, []);

  return { data, isPending, error, refetch };
}

/* -------------------------------------------------------------------------- */
/* WebAuthn option / response conversion                                      */
/* -------------------------------------------------------------------------- */

interface CredentialDescriptorJSON {
  id: string;
  type: PublicKeyCredentialType;
  transports?: AuthenticatorTransport[];
}

interface AuthenticationOptionsJSON {
  challenge: string;
  timeout?: number;
  rpId?: string;
  allowCredentials?: CredentialDescriptorJSON[];
  userVerification?: UserVerificationRequirement;
  extensions?: AuthenticationExtensionsClientInputs;
}

interface RegistrationOptionsJSON {
  challenge: string;
  rp: PublicKeyCredentialRpEntity;
  user: {
    id: string;
    name: string;
    displayName: string;
  };
  pubKeyCredParams: PublicKeyCredentialParameters[];
  timeout?: number;
  excludeCredentials?: CredentialDescriptorJSON[];
  authenticatorSelection?: AuthenticatorSelectionCriteria;
  attestation?: AttestationConveyancePreference;
  extensions?: AuthenticationExtensionsClientInputs;
}

function unwrapPublicKey<T>(raw: T | { publicKey: T }): T {
  if (raw && typeof raw === 'object' && 'publicKey' in raw) {
    return (raw as { publicKey: T }).publicKey;
  }
  return raw as T;
}

function decodeCredentialDescriptors(
  list?: CredentialDescriptorJSON[],
): PublicKeyCredentialDescriptor[] | undefined {
  if (!list) return undefined;
  return list.map((item) => ({
    ...item,
    id: base64UrlToUint8Array(item.id),
  }));
}

function serializeAuthenticationCredential(cred: PublicKeyCredential) {
  const response = cred.response as AuthenticatorAssertionResponse;
  return {
    id: cred.id,
    rawId: arrayBufferToBase64Url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
    clientExtensionResults:
      typeof cred.getClientExtensionResults === 'function'
        ? cred.getClientExtensionResults()
        : {},
    response: {
      authenticatorData: arrayBufferToBase64Url(response.authenticatorData),
      clientDataJSON: arrayBufferToBase64Url(response.clientDataJSON),
      signature: arrayBufferToBase64Url(response.signature),
      userHandle: response.userHandle
        ? arrayBufferToBase64Url(response.userHandle)
        : undefined,
    },
  };
}

function serializeRegistrationCredential(cred: PublicKeyCredential) {
  const response = cred.response as AuthenticatorAttestationResponse;
  const transports =
    typeof response.getTransports === 'function' ? response.getTransports() : undefined;
  const authenticatorData =
    typeof response.getAuthenticatorData === 'function'
      ? response.getAuthenticatorData()
      : undefined;
  const publicKey =
    typeof response.getPublicKey === 'function' ? response.getPublicKey() : null;
  const publicKeyAlgorithm =
    typeof response.getPublicKeyAlgorithm === 'function'
      ? response.getPublicKeyAlgorithm()
      : undefined;

  return {
    id: cred.id,
    rawId: arrayBufferToBase64Url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
    clientExtensionResults:
      typeof cred.getClientExtensionResults === 'function'
        ? cred.getClientExtensionResults()
        : {},
    response: {
      attestationObject: arrayBufferToBase64Url(response.attestationObject),
      clientDataJSON: arrayBufferToBase64Url(response.clientDataJSON),
      transports,
      authenticatorData: authenticatorData
        ? arrayBufferToBase64Url(authenticatorData)
        : undefined,
      publicKey: publicKey ? arrayBufferToBase64Url(publicKey) : undefined,
      publicKeyAlgorithm,
    },
  };
}

/* -------------------------------------------------------------------------- */
/* Auth actions                                                               */
/* -------------------------------------------------------------------------- */

function triggerTwoFactorRedirect(): void {
  if (typeof window === 'undefined') return;
  const returnTo = new URLSearchParams(window.location.search).get('returnTo');
  const target = returnTo
    ? `/sign-in/two-factor?${new URLSearchParams({ returnTo })}`
    : '/sign-in/two-factor';
  window.location.assign(target);
}

export interface EmailSignInResponse {
  user?: AuthUser;
  token?: string;
  redirect?: boolean;
  url?: string;
  twoFactorRedirect?: boolean;
}

export const signIn = {
  async email(input: {
    email: string;
    password: string;
    rememberMe?: boolean;
    callbackURL?: string;
  }): Promise<AuthResult<EmailSignInResponse>> {
    const result = await authFetch<EmailSignInResponse>('/sign-in/email', {
      method: 'POST',
      body: input,
    });
    if (!result.error) {
      if (result.data?.twoFactorRedirect) {
        triggerTwoFactorRedirect();
      } else {
        notifySessionChange();
      }
    }
    return result;
  },

  async passkey(options?: {
    autoFill?: boolean;
  }): Promise<AuthResult<{ session?: AuthSession; user?: AuthUser }>> {
    if (
      typeof navigator === 'undefined' ||
      !navigator.credentials ||
      typeof navigator.credentials.get !== 'function'
    ) {
      return {
        data: null,
        error: {
          code: 'WEBAUTHN_UNSUPPORTED',
          message: 'Passkeys are not supported in this browser.',
        },
      };
    }

    const optsResult = await authFetch<
      AuthenticationOptionsJSON | { publicKey: AuthenticationOptionsJSON }
    >('/passkey/generate-authenticate-options', { method: 'GET' });
    if (optsResult.error || !optsResult.data) {
      return {
        data: null,
        error: optsResult.error ?? {
          code: 'PASSKEY_OPTIONS_FAILED',
          message: 'Could not start passkey sign-in.',
        },
      };
    }

    const raw = unwrapPublicKey(optsResult.data);
    const publicKey: PublicKeyCredentialRequestOptions = {
      challenge: base64UrlToUint8Array(raw.challenge),
      timeout: raw.timeout,
      rpId: raw.rpId,
      allowCredentials: decodeCredentialDescriptors(raw.allowCredentials),
      userVerification: raw.userVerification,
      extensions: raw.extensions,
    };

    let credential: Credential | null;
    try {
      credential = await navigator.credentials.get({
        publicKey,
        mediation: options?.autoFill ? 'conditional' : undefined,
      });
    } catch (err) {
      return {
        data: null,
        error: {
          code: 'PASSKEY_CANCELLED',
          message:
            err instanceof Error ? err.message : 'The passkey request was cancelled.',
        },
      };
    }

    if (!credential || credential.type !== 'public-key') {
      return {
        data: null,
        error: {
          code: 'PASSKEY_EMPTY',
          message: 'No passkey credential was returned.',
        },
      };
    }

    const verified = await authFetch<{ session?: AuthSession; user?: AuthUser }>(
      '/passkey/verify-authentication',
      {
        method: 'POST',
        body: {
          response: serializeAuthenticationCredential(credential as PublicKeyCredential),
        },
      },
    );
    if (!verified.error) notifySessionChange();
    return verified;
  },
};

export const signUp = {
  async email(input: {
    email: string;
    password: string;
    name: string;
    callbackURL?: string;
  }): Promise<AuthResult<{ user?: AuthUser; token?: string }>> {
    const result = await authFetch<{ user?: AuthUser; token?: string }>(
      '/sign-up/email',
      {
        method: 'POST',
        body: input,
      },
    );
    if (!result.error) notifySessionChange();
    return result;
  },
};

export async function signOut(): Promise<AuthResult<{ success?: boolean }>> {
  const result = await authFetch<{ success?: boolean }>('/sign-out', {
    method: 'POST',
    body: {},
  });
  notifySessionChange();
  return result;
}

export async function requestPasswordReset(input: {
  email: string;
  redirectTo?: string;
}): Promise<AuthResult<{ status?: boolean; message?: string }>> {
  return authFetch<{ status?: boolean; message?: string }>('/request-password-reset', {
    method: 'POST',
    body: input,
  });
}

export async function resetPassword(input: {
  newPassword: string;
  token: string;
}): Promise<AuthResult<{ status?: boolean }>> {
  return authFetch<{ status?: boolean }>('/reset-password', {
    method: 'POST',
    body: input,
  });
}

export async function sendVerificationEmail(input: {
  email: string;
  callbackURL?: string;
}): Promise<AuthResult<{ status?: boolean }>> {
  return authFetch<{ status?: boolean }>('/send-verification-email', {
    method: 'POST',
    body: input,
  });
}

export async function updateUser(input: {
  name?: string;
  image?: string | null;
}): Promise<AuthResult<{ status?: boolean; user?: AuthUser }>> {
  const result = await authFetch<{ status?: boolean; user?: AuthUser }>('/update-user', {
    method: 'POST',
    body: input,
  });
  if (!result.error) notifySessionChange();
  return result;
}

export async function changePassword(input: {
  currentPassword: string;
  newPassword: string;
  revokeOtherSessions?: boolean;
}): Promise<AuthResult<{ token?: string; user?: AuthUser }>> {
  return authFetch<{ token?: string; user?: AuthUser }>('/change-password', {
    method: 'POST',
    body: input,
  });
}

export interface TwoFactorEnableResponse {
  method: 'totp';
  totpURI: string;
  backupCodes: string[];
}

export const twoFactor = {
  async enable(input: {
    password: string;
    issuer?: string;
    method?: 'totp';
  }): Promise<AuthResult<TwoFactorEnableResponse>> {
    const result = await authFetch<{
      method?: string;
      totpURI?: string;
      backupCodes?: string[];
    }>('/two-factor/enable', {
      method: 'POST',
      body: input,
    });
    if (result.error || !result.data || typeof result.data.totpURI !== 'string') {
      return {
        data: null,
        error: result.error ?? {
          code: 'TWO_FACTOR_ENABLE_FAILED',
          message: 'Could not enable two-step verification.',
        },
      };
    }
    return {
      data: {
        method: (result.data.method === 'totp' || !result.data.method
          ? 'totp'
          : result.data.method) as 'totp',
        totpURI: result.data.totpURI,
        backupCodes: Array.isArray(result.data.backupCodes)
          ? result.data.backupCodes
          : [],
      },
      error: null,
    };
  },

  async disable(input: { password: string }): Promise<AuthResult<{ status?: boolean }>> {
    const result = await authFetch<{ status?: boolean }>('/two-factor/disable', {
      method: 'POST',
      body: input,
    });
    if (!result.error) notifySessionChange();
    return result;
  },

  async verifyTotp(input: {
    code: string;
    trustDevice?: boolean;
  }): Promise<AuthResult<{ token?: string; user?: AuthUser; status?: boolean }>> {
    const result = await authFetch<{
      token?: string;
      user?: AuthUser;
      status?: boolean;
    }>('/two-factor/verify-totp', {
      method: 'POST',
      body: input,
    });
    if (!result.error) notifySessionChange();
    return result;
  },

  async verifyBackupCode(input: {
    code: string;
    trustDevice?: boolean;
  }): Promise<AuthResult<{ token?: string; user?: AuthUser; status?: boolean }>> {
    const result = await authFetch<{
      token?: string;
      user?: AuthUser;
      status?: boolean;
    }>('/two-factor/verify-backup-code', {
      method: 'POST',
      body: input,
    });
    if (!result.error) notifySessionChange();
    return result;
  },
};

export const passkey = {
  async addPasskey(input?: {
    name?: string;
    authenticatorAttachment?: AuthenticatorAttachment;
  }): Promise<AuthResult<UserPasskey>> {
    if (
      typeof navigator === 'undefined' ||
      !navigator.credentials ||
      typeof navigator.credentials.create !== 'function'
    ) {
      return {
        data: null,
        error: {
          code: 'WEBAUTHN_UNSUPPORTED',
          message: 'Passkeys are not supported in this browser.',
        },
      };
    }

    const optsResult = await authFetch<
      RegistrationOptionsJSON | { publicKey: RegistrationOptionsJSON }
    >('/passkey/generate-register-options', {
      method: 'GET',
      query: {
        name: input?.name,
        authenticatorAttachment: input?.authenticatorAttachment,
      },
    });
    if (optsResult.error || !optsResult.data) {
      return {
        data: null,
        error: optsResult.error ?? {
          code: 'PASSKEY_OPTIONS_FAILED',
          message: 'Could not start passkey registration.',
        },
      };
    }

    const raw = unwrapPublicKey(optsResult.data);
    const publicKey: PublicKeyCredentialCreationOptions = {
      challenge: base64UrlToUint8Array(raw.challenge),
      rp: raw.rp,
      user: {
        ...raw.user,
        id: base64UrlToUint8Array(raw.user.id),
      },
      pubKeyCredParams: raw.pubKeyCredParams,
      timeout: raw.timeout,
      excludeCredentials: decodeCredentialDescriptors(raw.excludeCredentials),
      authenticatorSelection: raw.authenticatorSelection,
      attestation: raw.attestation,
      extensions: raw.extensions,
    };

    let credential: Credential | null;
    try {
      credential = await navigator.credentials.create({ publicKey });
    } catch (err) {
      return {
        data: null,
        error: {
          code: 'PASSKEY_CANCELLED',
          message:
            err instanceof Error
              ? err.message
              : 'The passkey registration was cancelled.',
        },
      };
    }

    if (!credential || credential.type !== 'public-key') {
      return {
        data: null,
        error: {
          code: 'PASSKEY_EMPTY',
          message: 'No passkey credential was created.',
        },
      };
    }

    return authFetch<UserPasskey>('/passkey/verify-registration', {
      method: 'POST',
      body: {
        response: serializeRegistrationCredential(credential as PublicKeyCredential),
        name: input?.name,
      },
    });
  },

  async listUserPasskeys(): Promise<AuthResult<UserPasskey[]>> {
    return authFetch<UserPasskey[]>('/passkey/list-user-passkeys', {
      method: 'GET',
    });
  },

  async deletePasskey(input: { id: string }): Promise<AuthResult<{ status?: boolean }>> {
    return authFetch<{ status?: boolean }>('/passkey/delete-passkey', {
      method: 'POST',
      body: input,
    });
  },
};

export const authClient = {
  $fetch: authFetch,
  useSession,
  getSession,
  signIn,
  signUp,
  signOut,
  requestPasswordReset,
  resetPassword,
  sendVerificationEmail,
  updateUser,
  changePassword,
  twoFactor,
  passkey,
};

export type AuthClient = typeof authClient;
