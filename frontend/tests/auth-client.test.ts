import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  arrayBufferToBase64Url,
  authClient,
  base64UrlToUint8Array,
  passkey,
  requestPasswordReset,
  resetPassword,
  sendVerificationEmail,
  signIn,
  signOut,
  twoFactor,
  useSession,
} from '@/lib/auth/client';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('auth/client', () => {
  it('round-trips base64url <-> Uint8Array using pure browser Web APIs', () => {
    const sample = new Uint8Array([0, 1, 2, 251, 252, 253, 254, 255]);
    const encoded = arrayBufferToBase64Url(sample);
    expect(encoded).not.toMatch(/[+/=]/);
    const decoded = base64UrlToUint8Array(encoded);
    expect(Array.from(decoded)).toEqual(Array.from(sample));
  });

  it('calls email sign-in, password reset, verification email, twoFactor, and signOut endpoints', async () => {
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ user: { id: 'u1' } }))
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(
        jsonResponse({
          totpURI: 'otpauth://totp/BlakPath:user?secret=JBSWY3DPEHPK3PXP',
          backupCodes: ['CODE-1', 'CODE-2'],
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(jsonResponse({ status: true }))
      .mockResolvedValueOnce(jsonResponse({ success: true }));

    const signedIn = await signIn.email({
      email: 'staff@example.org',
      password: 'correct-horse-battery-staple',
      rememberMe: true,
      callbackURL: '/home',
    });
    expect(signedIn.error).toBeNull();
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/auth/sign-in/email',
      expect.objectContaining({ method: 'POST', credentials: 'same-origin' }),
    );

    await requestPasswordReset({
      email: 'staff@example.org',
      redirectTo: '/reset-password',
    });
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      '/api/auth/request-password-reset',
      expect.objectContaining({ method: 'POST' }),
    );

    await resetPassword({ newPassword: 'new-long-password', token: 'tok-1' });
    expect(fetchMock).toHaveBeenNthCalledWith(
      3,
      '/api/auth/reset-password',
      expect.objectContaining({ method: 'POST' }),
    );

    await sendVerificationEmail({ email: 'staff@example.org', callbackURL: '/home' });
    expect(fetchMock).toHaveBeenNthCalledWith(
      4,
      '/api/auth/send-verification-email',
      expect.objectContaining({ method: 'POST' }),
    );

    const enabled = await twoFactor.enable({ password: 'pw', issuer: 'BlakPath' });
    expect(enabled.error).toBeNull();
    expect(enabled.data?.method).toBe('totp');
    expect(enabled.data?.backupCodes).toEqual(['CODE-1', 'CODE-2']);

    await twoFactor.verifyTotp({ code: '123456', trustDevice: false });
    expect(fetchMock).toHaveBeenNthCalledWith(
      6,
      '/api/auth/two-factor/verify-totp',
      expect.objectContaining({ method: 'POST' }),
    );

    await twoFactor.verifyBackupCode({ code: 'CODE-1' });
    expect(fetchMock).toHaveBeenNthCalledWith(
      7,
      '/api/auth/two-factor/verify-backup-code',
      expect.objectContaining({ method: 'POST' }),
    );

    await twoFactor.disable({ password: 'pw' });
    expect(fetchMock).toHaveBeenNthCalledWith(
      8,
      '/api/auth/two-factor/disable',
      expect.objectContaining({ method: 'POST' }),
    );

    await signOut();
    expect(fetchMock).toHaveBeenNthCalledWith(
      9,
      '/api/auth/sign-out',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('handles passkey registration, authentication, listing, and deletion', async () => {
    const challenge = arrayBufferToBase64Url(new Uint8Array([10, 20, 30, 40]));
    const userId = arrayBufferToBase64Url(new Uint8Array([1, 2, 3, 4]));
    const credId = arrayBufferToBase64Url(new Uint8Array([5, 6, 7, 8]));

    const createMock = vi.fn().mockResolvedValue({
      id: credId,
      rawId: new Uint8Array([5, 6, 7, 8]).buffer,
      type: 'public-key',
      authenticatorAttachment: 'platform',
      getClientExtensionResults: () => ({}),
      response: {
        attestationObject: new Uint8Array([11, 12]).buffer,
        clientDataJSON: new Uint8Array([13, 14]).buffer,
        getTransports: () => ['internal'],
      },
    });
    const getMock = vi.fn().mockResolvedValue({
      id: credId,
      rawId: new Uint8Array([5, 6, 7, 8]).buffer,
      type: 'public-key',
      authenticatorAttachment: 'platform',
      getClientExtensionResults: () => ({}),
      response: {
        authenticatorData: new Uint8Array([21, 22]).buffer,
        clientDataJSON: new Uint8Array([23, 24]).buffer,
        signature: new Uint8Array([25, 26]).buffer,
        userHandle: new Uint8Array([1, 2, 3, 4]).buffer,
      },
    });

    Object.defineProperty(navigator, 'credentials', {
      configurable: true,
      value: { create: createMock, get: getMock },
    });

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        jsonResponse({
          challenge,
          rp: { name: 'BlakPath', id: 'localhost' },
          user: { id: userId, name: 'u@example.org', displayName: 'User' },
          pubKeyCredParams: [{ alg: -7, type: 'public-key' }],
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          id: 'pk-1',
          name: 'Work laptop',
          createdAt: '2026-01-01T00:00:00Z',
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          challenge,
          allowCredentials: [{ id: credId, type: 'public-key' }],
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ user: { id: 'u1' }, session: { id: 's1' } }))
      .mockResolvedValueOnce(
        jsonResponse([
          { id: 'pk-1', name: 'Work laptop', createdAt: '2026-01-01T00:00:00Z' },
        ]),
      )
      .mockResolvedValueOnce(jsonResponse({ status: true }));

    const added = await passkey.addPasskey({ name: 'Work laptop' });
    expect(added.error).toBeNull();
    expect(added.data?.id).toBe('pk-1');
    expect(createMock).toHaveBeenCalledTimes(1);

    const authed = await signIn.passkey();
    expect(authed.error).toBeNull();
    expect(getMock).toHaveBeenCalledTimes(1);

    const listed = await authClient.passkey.listUserPasskeys();
    expect(listed.data).toHaveLength(1);

    const deleted = await passkey.deletePasskey({ id: 'pk-1' });
    expect(deleted.error).toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(6);
  });

  it('loads and refetches session via useSession()', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        jsonResponse({
          user: {
            id: 'u1',
            email: 'a@example.org',
            name: 'Alex',
            emailVerified: true,
            twoFactorEnabled: false,
          },
          session: { id: 's1', userId: 'u1', expiresAt: '2027-01-01T00:00:00Z' },
        }),
      )
      .mockResolvedValueOnce(jsonResponse(null));

    const { result } = renderHook(() => useSession());
    await waitFor(() => expect(result.current.isPending).toBe(false));
    expect(result.current.data?.user.email).toBe('a@example.org');

    await act(async () => {
      await result.current.refetch();
    });
    expect(result.current.data).toBeNull();
  });
});
