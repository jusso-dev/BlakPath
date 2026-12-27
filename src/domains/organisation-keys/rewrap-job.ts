import { and, desc, eq } from 'drizzle-orm';
import { db, type Database } from '@/db/client';
import { organisationKeyRewraps, organisationKeys } from '@/db/schema';
import { recordPlatformAudit } from '@/domains/audit';
import type { KeyProvider } from '@/lib/encryption/key-provider';
import { createKeyProvider } from '@/lib/encryption/provider';
import {
  emptyRewrapState,
  runRewrapToCompletion,
  type FieldRewrapStore,
  type ObjectRewrapStore,
  type RewrapState,
} from '@/lib/encryption/rewrap';
import { logger } from '@/lib/observability/logger';
import { addJob, QueueName, type TenantJob } from '@/lib/queues';
import { clearFinishedJob } from '@/lib/queues/requeue';
import { rotateOrganisationKey, type KeyReplacement } from './service';
import { fieldStoreFor, objectStoreFor } from './rewrap-stores';

export interface PersistedRewrap {
  id: string;
  organisationId: string;
  fromKmsKeyArn: string;
  fromKeyVersion: number;
  toKmsKeyArn: string;
  toKeyVersion: number;
  status: 'running' | 'completed' | 'failed';
  phase: RewrapState['phase'];
  fieldsDone: number;
  fieldsTotal: number | null;
  objectsDone: number;
  objectsTotal: number | null;
  fieldCursor: string | null;
  objectCursor: string | null;
  lastError: string | null;
}

export interface ProcessRewrapDeps {
  load(rewrapId: string): Promise<PersistedRewrap | null>;
  save(row: PersistedRewrap): Promise<void>;
  clearPreviousKey(organisationId: string): Promise<void>;
  fields: FieldRewrapStore;
  objects: ObjectRewrapStore;
  provider: KeyProvider;
  audit(row: PersistedRewrap): Promise<void>;
}

/** Extra field passes for writes that were in flight when the key changed. */
const MAX_FIELD_PASSES = 5;

/**
 * Requests that loaded the old key just before the replacement can still commit
 * a field under it. Starting later lets them finish first.
 */
const REWRAP_START_DELAY_MS = 60_000;

interface KeyRewrapJob extends TenantJob {
  rewrapId: string;
}

function asPhase(value: string): RewrapState['phase'] {
  if (value === 'fields' || value === 'objects' || value === 'done') return value;
  throw new Error('Re-wrap phase is not recognised');
}

function asStatus(value: string): PersistedRewrap['status'] {
  if (value === 'running' || value === 'completed' || value === 'failed') return value;
  throw new Error('Re-wrap status is not recognised');
}

function errorName(error: unknown): string {
  if (error instanceof Error && /^[A-Za-z][A-Za-z0-9_]*$/.test(error.name)) {
    return error.name.slice(0, 80);
  }
  return 'Error';
}

function toState(row: PersistedRewrap): RewrapState {
  return {
    phase: row.phase,
    fieldCursor: row.fieldCursor,
    objectCursor: row.objectCursor,
    fieldsDone: row.fieldsDone,
    objectsDone: row.objectsDone,
    fieldsTotal: row.fieldsTotal,
    objectsTotal: row.objectsTotal,
  };
}

function withState(row: PersistedRewrap, state: RewrapState): PersistedRewrap {
  return {
    ...row,
    phase: state.phase,
    fieldCursor: state.fieldCursor,
    objectCursor: state.objectCursor,
    fieldsDone: state.fieldsDone,
    objectsDone: state.objectsDone,
    fieldsTotal: state.fieldsTotal,
    objectsTotal: state.objectsTotal,
  };
}

async function defaultDeps(
  organisationId: string,
  database: Database,
): Promise<ProcessRewrapDeps> {
  return {
    async load(rewrapId) {
      const rows = await database
        .select()
        .from(organisationKeyRewraps)
        .where(eq(organisationKeyRewraps.id, rewrapId))
        .limit(1);
      const row = rows[0];
      if (!row) return null;
      return {
        id: row.id,
        organisationId: row.organisationId,
        fromKmsKeyArn: row.fromKmsKeyArn,
        fromKeyVersion: row.fromKeyVersion,
        toKmsKeyArn: row.toKmsKeyArn,
        toKeyVersion: row.toKeyVersion,
        status: asStatus(row.status),
        phase: asPhase(row.phase),
        fieldsDone: row.fieldsDone,
        fieldsTotal: row.fieldsTotal,
        objectsDone: row.objectsDone,
        objectsTotal: row.objectsTotal,
        fieldCursor: row.fieldCursor,
        objectCursor: row.objectCursor,
        lastError: row.lastError,
      };
    },
    async save(row) {
      await database
        .update(organisationKeyRewraps)
        .set({
          status: row.status,
          phase: row.phase,
          fieldsDone: row.fieldsDone,
          fieldsTotal: row.fieldsTotal,
          objectsDone: row.objectsDone,
          objectsTotal: row.objectsTotal,
          fieldCursor: row.fieldCursor,
          objectCursor: row.objectCursor,
          lastError: row.lastError,
          finishedAt: row.status === 'completed' ? new Date() : null,
        })
        .where(eq(organisationKeyRewraps.id, row.id));
    },
    async clearPreviousKey(orgId) {
      await database
        .update(organisationKeys)
        .set({ previousKmsKeyArn: null, previousKeyVersion: null })
        .where(eq(organisationKeys.organisationId, orgId));
    },
    fields: fieldStoreFor(organisationId, database),
    objects: objectStoreFor(organisationId, database),
    provider: createKeyProvider(),
    async audit(row) {
      await recordPlatformAudit({
        action: 'key.rewrap_completed',
        resourceType: 'organisation_key_rewrap',
        resourceId: row.id,
        result: 'success',
        after: {
          data: {
            organisationId: row.organisationId,
            rewrapId: row.id,
            fieldsDone: row.fieldsDone,
            objectsDone: row.objectsDone,
            kmsKeyArn: row.toKmsKeyArn,
            keyVersion: row.toKeyVersion,
          },
          allow: [
            'organisationId',
            'rewrapId',
            'fieldsDone',
            'objectsDone',
            'kmsKeyArn',
            'keyVersion',
          ],
        },
      });
    },
  };
}

/**
 * Run one replacement to the end, checkpointing after every item. A throw
 * leaves the cursor on the last saved item and keeps the job `running`, so
 * the next attempt resumes. Already-rewrapped items are skipped. The previous
 * key is cleared only once no stored field is wrapped by it.
 */
export async function processOrganisationKeyRewrap(input: {
  organisationId: string;
  rewrapId: string;
  deps?: ProcessRewrapDeps;
  database?: Database;
}): Promise<RewrapState | null> {
  const deps =
    input.deps ?? (await defaultDeps(input.organisationId, input.database ?? db));
  const loaded = await deps.load(input.rewrapId);
  if (!loaded) return null;
  if (loaded.organisationId !== input.organisationId) {
    throw new Error('Re-wrap does not belong to this organisation');
  }
  if (loaded.status === 'completed') return toState(loaded);
  if (loaded.status === 'failed') throw new Error('Re-wrap has failed');

  let latest = loaded;
  const run = (state: RewrapState) =>
    runRewrapToCompletion({
      organisationId: latest.organisationId,
      fromArn: latest.fromKmsKeyArn,
      toArn: latest.toKmsKeyArn,
      toVersion: latest.toKeyVersion,
      state,
      fields: deps.fields,
      objects: deps.objects,
      provider: deps.provider,
      onCheckpoint: async (next) => {
        latest = withState(latest, next);
        latest = { ...latest, lastError: null, status: 'running' };
        await deps.save(latest);
      },
    });
  try {
    if (latest.phase !== 'done') await run(toState(latest));
    // Nothing opens under the old key once its ARN is cleared, so count what is
    // stored instead of trusting that the walk saw everything.
    for (
      let pass = 0;
      (await deps.fields.countUnder(latest.fromKmsKeyArn)) > 0;
      pass += 1
    ) {
      if (pass >= MAX_FIELD_PASSES) {
        throw new Error('Fields are still wrapped by the key being replaced');
      }
      await run({ ...toState(latest), phase: 'fields', fieldCursor: null });
    }
    await deps.clearPreviousKey(latest.organisationId);
    latest = {
      ...latest,
      status: 'completed',
      phase: 'done',
      lastError: null,
    };
    await deps.save(latest);
    await deps.audit(latest);
    return toState(latest);
  } catch (error) {
    latest = { ...latest, status: 'running', lastError: errorName(error) };
    await deps.save(latest);
    throw error;
  }
}

/** `-`, not `:`, so it is also the id the queue stores (see `addJob`). */
function rewrapJobId(rewrapId: string): string {
  return `key-rewrap-${rewrapId}`;
}

export async function enqueueKeyRewrap(input: {
  organisationId: string;
  rewrapId: string;
  correlationId: string;
}): Promise<void> {
  const payload: KeyRewrapJob = {
    organisationId: input.organisationId,
    correlationId: input.correlationId,
    rewrapId: input.rewrapId,
  };
  await addJob(QueueName.KeyRewrap, 'rewrap', payload, {
    jobId: rewrapJobId(input.rewrapId),
    delay: REWRAP_START_DELAY_MS,
  });
}

/**
 * Record the replacement, then queue the re-wrap. The replacement stands even if
 * the queue is unavailable: `resumeKeyReplacement` queues it later.
 */
export async function replaceOrganisationKey(input: {
  organisationId: string;
  kmsKeyArn: string;
  correlationId: string;
  database?: Database;
}): Promise<KeyReplacement> {
  const replaced = await rotateOrganisationKey(
    input.organisationId,
    input.kmsKeyArn,
    input.database,
  );
  try {
    await enqueueKeyRewrap({
      organisationId: input.organisationId,
      rewrapId: replaced.rewrapId,
      correlationId: input.correlationId,
    });
  } catch (err) {
    logger.error(
      { err, organisationId: input.organisationId, rewrapId: replaced.rewrapId },
      'key re-wrap not queued; left for the key health check',
    );
  }
  return replaced;
}

/**
 * Queue an unfinished re-wrap again when its job was lost or used up its
 * attempts. It continues from the last checkpoint. Without this the old key could
 * never be retired, because a second replacement is refused while one is running.
 * Returns whether a job was queued.
 */
export async function resumeKeyReplacement(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<boolean> {
  const { organisationId, correlationId } = input;
  const [running] = await db
    .select({ id: organisationKeyRewraps.id })
    .from(organisationKeyRewraps)
    .where(
      and(
        eq(organisationKeyRewraps.organisationId, organisationId),
        eq(organisationKeyRewraps.status, 'running'),
      ),
    )
    .orderBy(desc(organisationKeyRewraps.startedAt))
    .limit(1);
  if (!running) return false;
  const free = await clearFinishedJob(
    QueueName.KeyRewrap,
    rewrapJobId(running.id),
    input.now ?? new Date(),
  );
  if (!free) return false;
  await enqueueKeyRewrap({ organisationId, rewrapId: running.id, correlationId });
  logger.warn({ organisationId, rewrapId: running.id }, 'key re-wrap queued again');
  return true;
}

export { emptyRewrapState };
