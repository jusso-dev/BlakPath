import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { Logger } from 'pino';

const state = vi.hoisted(() => ({
  results: [] as unknown[][],
  sets: [] as unknown[],
  sent: [] as Array<{ to: string; subject: string; text: string }>,
  token: 'sealed-join-token-value',
  opened: [] as unknown[][],
}));

vi.mock('@/db/tenant-db', () => {
  function chain() {
    const builder: Record<string, unknown> = {};
    const passthrough = () => builder;
    for (const method of ['from', 'innerJoin', 'where', 'limit']) {
      builder[method] = passthrough;
    }
    builder.set = (values: unknown) => {
      state.sets.push(values);
      return builder;
    };
    builder.then = (
      resolve: (value: unknown) => unknown,
      reject?: (reason: unknown) => unknown,
    ) => Promise.resolve(state.results.shift() ?? []).then(resolve, reject);
    return builder;
  }

  const db = {
    select: () => chain(),
    update: () => chain(),
  };
  return {
    scopeFor: () => ({
      organisationId: 'org-1',
      db,
      where: () => ({}),
    }),
  };
});

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openInvitationToken: vi.fn(async (...args: unknown[]) => {
    state.opened.push(args);
    return state.token;
  }),
}));

vi.mock('@/lib/email/mailer', () => ({
  sendEmail: vi.fn(
    async (input: {
      to: string;
      subject: string;
      text: string;
      failIfSuppressed?: boolean;
    }) => {
      state.sent.push(input);
    },
  ),
}));

const { sendEmail } = await import('@/lib/email/mailer');
const { deliverInvitationEmail } = await import('@/lib/email/invitation-delivery');

const logger = {
  info: vi.fn(),
  warn: vi.fn(),
  error: vi.fn(),
} as unknown as Logger;

const SEAL = {
  v: 2,
  kid: 'arn#1',
  ctx: { org_id: 'org-1', purpose: 'field' },
  iv: 'a',
  tag: 'b',
  wrappedDek: 'c',
  ciphertext: 'd',
};

beforeEach(() => {
  state.results.length = 0;
  state.sets.length = 0;
  state.sent.length = 0;
  state.opened.length = 0;
  vi.mocked(sendEmail).mockReset();
  vi.mocked(sendEmail).mockImplementation(async (input) => {
    state.sent.push(input);
  });
});

describe('deliverInvitationEmail', () => {
  it('composes the membership message from the row, not the job', async () => {
    const recipient = 'member@example.com';
    state.results.push([
      {
        email: recipient,
        status: 'pending',
        expiresAt: new Date(Date.now() + 86_400_000),
        tokenHash: 'hash-1',
        tokenSeal: SEAL,
        roleName: 'Member',
        organisationName: 'Example Council',
      },
    ]);

    const job = {
      kind: 'membership' as const,
      organisationId: 'org-1',
      invitationId: 'inv-1',
      jobId: 'membership-invitation:inv-1:1',
      logger,
    };
    expect(JSON.stringify(job)).not.toContain(recipient);
    expect(JSON.stringify(job)).not.toContain(state.token);

    await deliverInvitationEmail(job);

    // The seal is opened under the tenant key, bound to this invitation row.
    expect(state.opened[0]?.slice(0, 3)).toEqual([
      'org-1',
      'membership_invitations',
      'inv-1',
    ]);
    expect(state.sent).toHaveLength(1);
    expect(state.sent[0]).toMatchObject({ to: recipient, failIfSuppressed: true });
    expect(state.sent[0]?.text).toContain(`/join/${state.token}`);
    expect(state.sent[0]?.text).toContain('Example Council');
    expect(state.sets).toEqual([{ tokenSeal: null }]);
  });

  it('keeps the token seal when a membership or form invitation recipient is suppressed', async () => {
    const suppressed = new Error('Email recipient is suppressed');
    suppressed.name = 'EmailSuppressedError';
    vi.mocked(sendEmail).mockRejectedValue(suppressed);

    state.results.push([
      {
        email: 'bounced@example.com',
        status: 'pending',
        expiresAt: new Date(Date.now() + 86_400_000),
        tokenHash: 'hash-2',
        tokenSeal: SEAL,
        roleName: 'Member',
        organisationName: 'Example Council',
      },
    ]);
    await deliverInvitationEmail({
      kind: 'membership',
      organisationId: 'org-1',
      invitationId: 'inv-2',
      jobId: 'membership-invitation:inv-2:1',
      logger,
    });
    expect(state.sets).toEqual([]);

    state.results.push([
      {
        recipientEmail: 'bounced@example.com',
        recipientName: 'Applicant',
        status: 'pending',
        expiresAt: new Date(Date.now() + 86_400_000),
        tokenHash: 'hash-3',
        tokenSeal: SEAL,
        formTitle: 'Intake form',
      },
    ]);
    await deliverInvitationEmail({
      kind: 'form',
      organisationId: 'org-1',
      invitationId: 'inv-3',
      jobId: 'form-invitation:inv-3:1',
      logger,
    });
    expect(state.sets).toEqual([]);
  });
});
