import { describe, expect, it } from 'vitest';
import {
  MIN_PBKDF2_ITERATIONS,
  createOrgKey,
  deriveStaffKekFromPassphrase,
  deriveStaffKekFromPrf,
  enrolStaff,
  exportOrgPublicKey,
  grantOrgKey,
  importOrgPublicKey,
  openNote,
  openOrgKey,
  publicKeyFingerprint,
  rotateOrgKey,
  sealNote,
  unlockStaff,
  type OrgKey,
  type OrgKeyGrant,
  type OrgPublicKeyRecord,
  type SealedNote,
  type StaffKeyRecord,
} from '@/lib/encryption/tier2-prototype';

/**
 * Tier 2 design-spike prototype (#124). Proves, with WebCrypto only, that a
 * genealogy note written by one staff member can be read by another, that the
 * server-side shapes hold no plaintext, and that a leaver loses access after
 * rotation. The prototype is not wired into the app.
 */

const ORG = '0192a6f0-0000-7000-8000-000000000001';
const OTHER_ORG = '0192a6f0-0000-7000-8000-000000000002';
const ALICE = 'user-alice';
const BOB = 'user-bob';
const CAROL = 'user-carol';
const RECORD = 'family-link-1';
const NOTE =
  'Aunty told us her grandmother was born at the old mission in 1931 (fictional test text).';

const random = (n: number) => globalThis.crypto.getRandomValues(new Uint8Array(n));

const subtle = globalThis.crypto.subtle;

function toBase64(bytes: ArrayBuffer | Uint8Array): string {
  const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  let bin = '';
  for (const b of view) bin += String.fromCharCode(b);
  return btoa(bin);
}

function fromBase64(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function flipFirstBase64Byte(b64: string): string {
  const bytes = fromBase64(b64);
  bytes[0] = (bytes[0]! ^ 0xff) & 0xff;
  return toBase64(bytes);
}

/**
 * Alice unlocks with a passkey (WebAuthn PRF output, simulated as 32 random
 * bytes). Bob unlocks with a Tier 2 passphrase. Both receive grants of org key
 * v1 from the founding admin flow.
 */
async function setup() {
  const alicePrf = random(32);
  const aliceKek = await deriveStaffKekFromPrf(alicePrf, { orgId: ORG, userId: ALICE });
  const alice = await enrolStaff({ orgId: ORG, userId: ALICE }, aliceKek);

  const bobSalt = random(16);
  const bobKek = await deriveStaffKekFromPassphrase(
    'correct horse battery staple',
    bobSalt,
  );
  const bob = await enrolStaff({ orgId: ORG, userId: BOB }, bobKek);

  const orgKey = await createOrgKey(ORG, 1);
  const orgPublic = await exportOrgPublicKey(orgKey);
  const grants: Record<string, OrgKeyGrant> = {
    [ALICE]: await grantOrgKey(orgKey, alice),
    [BOB]: await grantOrgKey(orgKey, bob),
  };
  return { alicePrf, aliceKek, alice, bobSalt, bobKek, bob, orgKey, orgPublic, grants };
}

async function readAs(
  record: StaffKeyRecord,
  kek: CryptoKey,
  grant: OrgKeyGrant,
  orgPublic: Awaited<ReturnType<typeof exportOrgPublicKey>>,
  note: SealedNote,
) {
  const session = await unlockStaff(record, kek);
  const orgKey = await openOrgKey(grant, session, orgPublic);
  return openNote(note, orgKey);
}

describe('Tier 2 prototype: genealogy note across two staff', () => {
  it('lets a note written by one staff member be read by another', async () => {
    const s = await setup();

    // Alice writes. Writing needs only the org public key.
    const note = await sealNote(s.orgPublic, RECORD, NOTE);

    // Both read in their own "browser" with their own unlock secret.
    expect(await readAs(s.alice, s.aliceKek, s.grants[ALICE]!, s.orgPublic, note)).toBe(
      NOTE,
    );
    expect(await readAs(s.bob, s.bobKek, s.grants[BOB]!, s.orgPublic, note)).toBe(NOTE);
  });

  it('stores nothing the server could read', async () => {
    const s = await setup();
    const note = await sealNote(s.orgPublic, RECORD, NOTE);
    const serverState = JSON.stringify({
      staff: [s.alice, s.bob],
      orgPublic: s.orgPublic,
      grants: s.grants,
      notes: [note],
    });
    expect(serverState).not.toContain('old mission');
    expect(serverState).not.toContain('correct horse');
    // Sealing is randomised: the same text never produces the same ciphertext.
    const again = await sealNote(s.orgPublic, RECORD, NOTE);
    expect(again.box.ct).not.toBe(note.box.ct);
    expect(again.box.epk).not.toBe(note.box.epk);
  });

  it('keeps unlocked private keys non-extractable in a read session', async () => {
    const s = await setup();
    const session = await unlockStaff(s.alice, s.aliceKek);
    expect(session.privateKey.extractable).toBe(false);
    const orgKey = await openOrgKey(s.grants[ALICE]!, session, s.orgPublic);
    expect(orgKey.privateKey.extractable).toBe(false);
    // An admin flow must ask for an extractable key explicitly.
    const adminKey = await openOrgKey(s.grants[ALICE]!, session, s.orgPublic, {
      extractable: true,
    });
    expect(adminKey.privateKey.extractable).toBe(true);
  });

  it('rejects a wrong passphrase or a wrong passkey', async () => {
    const s = await setup();
    const wrongPass = await deriveStaffKekFromPassphrase('wrong', s.bobSalt);
    await expect(unlockStaff(s.bob, wrongPass)).rejects.toThrow();
    const wrongPrf = await deriveStaffKekFromPrf(random(32), {
      orgId: ORG,
      userId: ALICE,
    });
    await expect(unlockStaff(s.alice, wrongPrf)).rejects.toThrow();
    // A staff record replayed under another user id fails the wrap AAD.
    await expect(unlockStaff({ ...s.alice, userId: BOB }, s.aliceKek)).rejects.toThrow();
  });

  it('refuses a passphrase KDF below the iteration floor', async () => {
    await expect(
      deriveStaffKekFromPassphrase('x', random(16), MIN_PBKDF2_ITERATIONS - 1),
    ).rejects.toThrow(/iterations/);
    await expect(deriveStaffKekFromPassphrase('x', random(8))).rejects.toThrow(/salt/);
  });

  it('binds a sealed note to its record, organisation and key version', async () => {
    const s = await setup();
    const note = await sealNote(s.orgPublic, RECORD, NOTE);
    const session = await unlockStaff(s.alice, s.aliceKek);
    const orgKey = await openOrgKey(s.grants[ALICE]!, session, s.orgPublic);

    // Moved to another row: GCM authentication fails.
    await expect(
      openNote({ ...note, recordId: 'family-link-2' }, orgKey),
    ).rejects.toThrow();
    // Relabelled as another tenant or version: refused before decrypting.
    await expect(openNote({ ...note, orgId: OTHER_ORG }, orgKey)).rejects.toThrow();
    await expect(openNote({ ...note, keyVersion: 2 }, orgKey)).rejects.toThrow();

    // Tampered ciphertext.
    const ct = note.box.ct;
    const flipped = (ct[0] === 'A' ? 'B' : 'A') + ct.slice(1);
    await expect(
      openNote({ ...note, box: { ...note.box, ct: flipped } }, orgKey),
    ).rejects.toThrow();

    // Tampered IV.
    await expect(
      openNote(
        { ...note, box: { ...note.box, iv: flipFirstBase64Byte(note.box.iv) } },
        orgKey,
      ),
    ).rejects.toThrow();

    // Tampered ephemeral public key.
    await expect(
      openNote(
        { ...note, box: { ...note.box, epk: flipFirstBase64Byte(note.box.epk) } },
        orgKey,
      ),
    ).rejects.toThrow();

    // Unsupported format version.
    await expect(
      openNote({ ...note, box: { ...note.box, v: 2 as 1 } }, orgKey),
    ).rejects.toThrow(/Unsupported Tier 2 format/);
  });

  it('rejects purpose/field substitution and tampered wrapped staff keys', async () => {
    const s = await setup();
    const note = await sealNote(s.orgPublic, RECORD, NOTE);
    const aliceSession = await unlockStaff(s.alice, s.aliceKek);
    const orgKey = await openOrgKey(s.grants[ALICE]!, aliceSession, s.orgPublic);

    // Replaying an org_key_for_staff box as a genealogy_note fails HKDF/AAD binding.
    await expect(
      openNote(
        { orgId: ORG, recordId: ALICE, keyVersion: 1, box: s.grants[ALICE]!.box },
        orgKey,
      ),
    ).rejects.toThrow();

    // Replaying a genealogy_note box as an org_key_for_staff grant fails HKDF/AAD binding.
    await expect(
      openOrgKey(
        { orgId: ORG, version: 1, userId: ALICE, box: note.box },
        aliceSession,
        s.orgPublic,
      ),
    ).rejects.toThrow();

    // Tampered wrapped staff key IV or ciphertext is rejected cleanly.
    await expect(
      unlockStaff(
        {
          ...s.alice,
          wrappedPrivateKey: {
            ...s.alice.wrappedPrivateKey,
            iv: flipFirstBase64Byte(s.alice.wrappedPrivateKey.iv),
          },
        },
        s.aliceKek,
      ),
    ).rejects.toThrow();
    await expect(
      unlockStaff(
        {
          ...s.alice,
          wrappedPrivateKey: {
            ...s.alice.wrappedPrivateKey,
            data: flipFirstBase64Byte(s.alice.wrappedPrivateKey.data),
          },
        },
        s.aliceKek,
      ),
    ).rejects.toThrow();

    // PRF output shorter than 32 bytes is refused.
    await expect(
      deriveStaffKekFromPrf(random(16), { orgId: ORG, userId: ALICE }),
    ).rejects.toThrow(/32 bytes/);
  });

  it('proves server-blindness: no plaintext, no raw key bytes, and no searchable token', async () => {
    const s = await setup();
    const noteA = await sealNote(s.orgPublic, RECORD, NOTE);
    const noteB = await sealNote(s.orgPublic, RECORD, NOTE);
    const noteOtherRecord = await sealNote(s.orgPublic, 'family-link-2', NOTE);

    const serverPayload = JSON.stringify({
      staff: [s.alice, s.bob],
      orgPublic: s.orgPublic,
      grants: s.grants,
      notes: [noteA, noteB, noteOtherRecord],
    });

    // Zero plaintext substrings (case-insensitive) or base64-encoded UTF-8 plaintext.
    const lowered = serverPayload.toLowerCase();
    for (const fragment of ['aunty', 'grandmother', 'old mission', '1931', 'fictional']) {
      expect(lowered).not.toContain(fragment);
    }
    expect(serverPayload).not.toContain(toBase64(new TextEncoder().encode(NOTE)));

    // Zero raw org private key bytes (full PKCS#8 or 16-byte slices) in serialized payload.
    const rawOrgPkcs8 = new Uint8Array(
      await subtle.exportKey('pkcs8', s.orgKey.privateKey),
    );
    expect(serverPayload).not.toContain(toBase64(rawOrgPkcs8));
    expect(serverPayload).not.toContain(toBase64(rawOrgPkcs8.slice(16, 40)));
    expect(serverPayload).not.toContain(toBase64(rawOrgPkcs8.slice(-24)));

    // Zero deterministic or searchable token: identical notes produce distinct IV, EPK and CT,
    // and SealedNote exposes no blind-index / search / preview field.
    expect(Object.keys(noteA).sort()).toEqual(['box', 'keyVersion', 'orgId', 'recordId']);
    expect(Object.keys(noteA.box).sort()).toEqual(['ct', 'epk', 'iv', 'v']);
    expect(noteA.box.iv).not.toBe(noteB.box.iv);
    expect(noteA.box.epk).not.toBe(noteB.box.epk);
    expect(noteA.box.ct).not.toBe(noteB.box.ct);
    expect(noteA.box.ct).not.toBe(noteOtherRecord.box.ct);
  });

  it('will not open a grant addressed to someone else', async () => {
    const s = await setup();
    const bobSession = await unlockStaff(s.bob, s.bobKek);
    await expect(openOrgKey(s.grants[ALICE]!, bobSession, s.orgPublic)).rejects.toThrow();
    // Re-labelling Alice's grant as Bob's fails the grant AAD.
    await expect(
      openOrgKey({ ...s.grants[ALICE]!, userId: BOB }, bobSession, s.orgPublic),
    ).rejects.toThrow();
  });

  it('refuses to grant the org key to another organisation’s staff key', async () => {
    const s = await setup();
    const kek = await deriveStaffKekFromPrf(random(32), {
      orgId: OTHER_ORG,
      userId: CAROL,
    });
    const outsider = await enrolStaff({ orgId: OTHER_ORG, userId: CAROL }, kek);
    await expect(grantOrgKey(s.orgKey, outsider)).rejects.toThrow(/another organisation/);
  });
});

describe('Tier 2 prototype: joiner and leaver', () => {
  it('lets an existing staff member grant access to a joiner', async () => {
    const s = await setup();
    const note = await sealNote(s.orgPublic, RECORD, NOTE);

    const carolKek = await deriveStaffKekFromPrf(random(32), {
      orgId: ORG,
      userId: CAROL,
    });
    const carol = await enrolStaff({ orgId: ORG, userId: CAROL }, carolKek);

    // Alice compares Carol's fingerprint out of band before granting.
    const fp = await publicKeyFingerprint(carol.publicKey);
    expect(fp).toMatch(/^[0-9a-f]{64}$/);

    const aliceSession = await unlockStaff(s.alice, s.aliceKek);
    const adminKey = await openOrgKey(s.grants[ALICE]!, aliceSession, s.orgPublic, {
      extractable: true,
    });
    const carolGrant = await grantOrgKey(adminKey, carol);

    // Server-side grant payload leaks neither raw org private key bytes nor note plaintext.
    const serializedGrant = JSON.stringify(carolGrant);
    const rawOrgPkcs8 = new Uint8Array(
      await subtle.exportKey('pkcs8', adminKey.privateKey),
    );
    expect(serializedGrant).not.toContain(toBase64(rawOrgPkcs8));
    expect(serializedGrant).not.toContain(toBase64(rawOrgPkcs8.slice(-24)));
    expect(serializedGrant.toLowerCase()).not.toContain('old mission');

    expect(await readAs(carol, carolKek, carolGrant, s.orgPublic, note)).toBe(NOTE);

    // Carol stays authorised through a subsequent leaver rotation (v1 -> v2) removing Bob.
    const note2 = await sealNote(s.orgPublic, 'family-link-2', 'Second restricted note.');
    const rotated = await rotateOrgKey(adminKey, [s.alice, carol], [note, note2]);
    expect(rotated.grants.map((g) => g.userId)).toEqual([ALICE, CAROL]);
    const carolGrantV2 = rotated.grants.find((g) => g.userId === CAROL)!;
    expect(
      await readAs(carol, carolKek, carolGrantV2, rotated.orgPublic, rotated.notes[0]!),
    ).toBe(NOTE);
    expect(
      await readAs(carol, carolKek, carolGrantV2, rotated.orgPublic, rotated.notes[1]!),
    ).toBe('Second restricted note.');

    // Bob's retained v1 key opens none of the re-sealed notes.
    const bobSession = await unlockStaff(s.bob, s.bobKek);
    const bobRetainedV1 = await openOrgKey(s.grants[BOB]!, bobSession, s.orgPublic);
    for (const resealed of rotated.notes) {
      await expect(openNote(resealed, bobRetainedV1)).rejects.toThrow();
      await expect(
        openNote({ ...resealed, keyVersion: 1 }, bobRetainedV1),
      ).rejects.toThrow();
    }
  });

  it('revokes a leaver: after rotation their retained key opens nothing', async () => {
    const s = await setup();
    const before = await sealNote(s.orgPublic, RECORD, NOTE);

    // Worst case: Bob, before leaving, kept his unlocked v1 org private key.
    const bobSession = await unlockStaff(s.bob, s.bobKek);
    const bobRetainedV1 = await openOrgKey(s.grants[BOB]!, bobSession, s.orgPublic);
    expect(await openNote(before, bobRetainedV1)).toBe(NOTE);

    // Alice runs the leaver flow: rotate to v2 for remaining staff only.
    const aliceSession = await unlockStaff(s.alice, s.aliceKek);
    const aliceV1 = await openOrgKey(s.grants[ALICE]!, aliceSession, s.orgPublic, {
      extractable: true,
    });
    const rotated = await rotateOrgKey(aliceV1, [s.alice], [before]);

    expect(rotated.orgPublic.version).toBe(2);
    expect(rotated.grants.map((g) => g.userId)).toEqual([ALICE]);
    const [resealed] = rotated.notes;
    expect(resealed!.keyVersion).toBe(2);
    expect(resealed!.box.ct).not.toBe(before.box.ct);

    // Alice still reads under v2.
    const aliceGrantV2 = rotated.grants[0]!;
    expect(
      await readAs(s.alice, s.aliceKek, aliceGrantV2, rotated.orgPublic, resealed!),
    ).toBe(NOTE);

    // Bob has no v2 grant, and his old v1 grant does not match the v2 key.
    expect(rotated.grants.some((g) => g.userId === BOB)).toBe(false);
    await expect(
      openOrgKey(s.grants[BOB]!, bobSession, rotated.orgPublic),
    ).rejects.toThrow();

    // His retained v1 key does not open the resealed note, even relabelled.
    await expect(openNote(resealed!, bobRetainedV1)).rejects.toThrow();
    await expect(
      openNote({ ...resealed!, keyVersion: 1 }, bobRetainedV1),
    ).rejects.toThrow();

    // Nor anything written after he left.
    const after = await sealNote(
      rotated.orgPublic,
      'family-link-9',
      'Written after Bob left.',
    );
    await expect(openNote({ ...after, keyVersion: 1 }, bobRetainedV1)).rejects.toThrow();
  });
});

/**
 * Dual-control RSA-4096 escrow wrap & recovery helpers using WebCrypto only
 * (`RSA-OAEP` + `SHA-256`), matching `infra/aws/escrow-vault.example.yaml`
 * (`KeySpec: RSA_4096`, `RSAES_OAEP_SHA_256`) and `docs/key-escrow-runbook.md` (#123).
 */
interface Tier2EscrowPackage {
  orgId: string;
  keyVersion: number;
  algorithm: 'RSAES_OAEP_SHA_256';
  sealedOrgKeyB64: string;
}

function escrowFramePrefix(orgId: string, version: number): Uint8Array {
  return new TextEncoder().encode(`BPEK:${orgId}:v${version}:`);
}

async function sealOrgKeyToEscrow(
  orgKey: OrgKey,
  escrowPublicKey: CryptoKey,
): Promise<Tier2EscrowPackage> {
  const pkcs8 = new Uint8Array(await subtle.exportKey('pkcs8', orgKey.privateKey));
  const prefix = escrowFramePrefix(orgKey.orgId, orgKey.version);
  const framed = new Uint8Array(prefix.length + pkcs8.length);
  framed.set(prefix, 0);
  framed.set(pkcs8, prefix.length);
  try {
    const sealed = await subtle.encrypt({ name: 'RSA-OAEP' }, escrowPublicKey, framed);
    return {
      orgId: orgKey.orgId,
      keyVersion: orgKey.version,
      algorithm: 'RSAES_OAEP_SHA_256',
      sealedOrgKeyB64: toBase64(sealed),
    };
  } finally {
    pkcs8.fill(0);
    framed.fill(0);
  }
}

async function recoverOrgKeyFromEscrow(
  pkg: Tier2EscrowPackage,
  escrowPrivateKey: CryptoKey,
  orgPublic: OrgPublicKeyRecord,
): Promise<OrgKey> {
  if (pkg.orgId !== orgPublic.orgId || pkg.keyVersion !== orgPublic.version) {
    throw new Error('Escrow package does not match expected organisation key version');
  }
  const decrypted = new Uint8Array(
    await subtle.decrypt(
      { name: 'RSA-OAEP' },
      escrowPrivateKey,
      fromBase64(pkg.sealedOrgKeyB64),
    ),
  );
  const expectedPrefix = escrowFramePrefix(pkg.orgId, pkg.keyVersion);
  try {
    if (decrypted.length <= expectedPrefix.length) {
      throw new Error('Invalid escrow framing');
    }
    for (let i = 0; i < expectedPrefix.length; i++) {
      if (decrypted[i] !== expectedPrefix[i]) {
        throw new Error('Escrow package binding mismatch');
      }
    }
    const pkcs8 = decrypted.slice(expectedPrefix.length);
    const privateKey = await subtle.importKey(
      'pkcs8',
      pkcs8,
      { name: 'ECDH', namedCurve: 'P-256' },
      true,
      ['deriveBits'],
    );
    return {
      orgId: pkg.orgId,
      version: pkg.keyVersion,
      publicKey: await importOrgPublicKey(orgPublic),
      privateKey,
    };
  } finally {
    decrypted.fill(0);
  }
}

describe('Tier 2 prototype: RSA-4096 dual-control escrow recovery (#123)', () => {
  it('recovers the org key after total staff lockout and rotates so the spent escrow package opens no future notes', async () => {
    const s = await setup();
    const note = await sealNote(s.orgPublic, RECORD, NOTE);

    // Provision RSA-4096 escrow vault keypair (mirrors infra/aws/escrow-vault.example.yaml).
    const escrowVaultKey = await subtle.generateKey(
      {
        name: 'RSA-OAEP',
        modulusLength: 4096,
        publicExponent: new Uint8Array([1, 0, 1]),
        hash: 'SHA-256',
      },
      false,
      ['encrypt', 'decrypt'],
    );

    // At onboarding, the founding admin seals org private key v1 to the escrow public key.
    const escrowPkg = await sealOrgKeyToEscrow(s.orgKey, escrowVaultKey.publicKey);

    // Escrow blob exposes no raw org key bytes and no plaintext.
    const rawOrgPkcs8 = new Uint8Array(
      await subtle.exportKey('pkcs8', s.orgKey.privateKey),
    );
    const serializedEscrow = JSON.stringify(escrowPkg);
    expect(serializedEscrow).not.toContain(toBase64(rawOrgPkcs8));
    expect(serializedEscrow).not.toContain(toBase64(rawOrgPkcs8.slice(-24)));
    expect(serializedEscrow.toLowerCase()).not.toContain('old mission');

    // Total staff lockout: Alice & Bob lost their unlock secrets; Carol enrols fresh.
    const carolKek = await deriveStaffKekFromPrf(random(32), {
      orgId: ORG,
      userId: CAROL,
    });
    const carol = await enrolStaff({ orgId: ORG, userId: CAROL }, carolKek);

    // Dual-control release (Officer A retrieves & enables key; Officer B decrypts).
    const recoveredV1 = await recoverOrgKeyFromEscrow(
      escrowPkg,
      escrowVaultKey.privateKey,
      s.orgPublic,
    );
    const carolGrantV1 = await grantOrgKey(recoveredV1, carol);
    expect(await readAs(carol, carolKek, carolGrantV1, s.orgPublic, note)).toBe(NOTE);

    // Per docs/key-escrow-runbook.md step 7: rotate immediately after recovery so the
    // spent v1 escrow material cannot open newly re-sealed or future v2 notes.
    const rotated = await rotateOrgKey(recoveredV1, [carol], [note]);
    const carolGrantV2 = rotated.grants[0]!;
    expect(
      await readAs(carol, carolKek, carolGrantV2, rotated.orgPublic, rotated.notes[0]!),
    ).toBe(NOTE);
    const postRecoveryNote = await sealNote(
      rotated.orgPublic,
      'family-link-10',
      'Written after escrow recovery rotation.',
    );
    await expect(openNote(rotated.notes[0]!, recoveredV1)).rejects.toThrow();
    await expect(
      openNote({ ...postRecoveryNote, keyVersion: 1 }, recoveredV1),
    ).rejects.toThrow();

    // Tampered escrow ciphertext, wrong vault key, and mismatched org/version fail cleanly.
    await expect(
      recoverOrgKeyFromEscrow(
        { ...escrowPkg, sealedOrgKeyB64: flipFirstBase64Byte(escrowPkg.sealedOrgKeyB64) },
        escrowVaultKey.privateKey,
        s.orgPublic,
      ),
    ).rejects.toThrow();

    await expect(
      recoverOrgKeyFromEscrow(escrowPkg, escrowVaultKey.privateKey, {
        ...s.orgPublic,
        orgId: OTHER_ORG,
      }),
    ).rejects.toThrow(/does not match/);

    const otherVaultKey = await subtle.generateKey(
      {
        name: 'RSA-OAEP',
        modulusLength: 4096,
        publicExponent: new Uint8Array([1, 0, 1]),
        hash: 'SHA-256',
      },
      false,
      ['encrypt', 'decrypt'],
    );
    await expect(
      recoverOrgKeyFromEscrow(escrowPkg, otherVaultKey.privateKey, s.orgPublic),
    ).rejects.toThrow();
  }, 15_000);
});
