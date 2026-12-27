import { z } from 'zod';
import { FEATURE_FLAG_KEYS } from './catalog';

export const setFeatureFlagSchema = z
  .object({
    key: z.enum(FEATURE_FLAG_KEYS),
    organisationId: z.uuid().nullable(),
    enabled: z.boolean(),
  })
  .strict();

export type SetFeatureFlagInput = z.infer<typeof setFeatureFlagSchema>;

export const clearFeatureFlagOverrideSchema = z
  .object({
    key: z.enum(FEATURE_FLAG_KEYS),
    organisationId: z.uuid().nullable(),
  })
  .strict();

export type ClearFeatureFlagOverrideInput = z.infer<
  typeof clearFeatureFlagOverrideSchema
>;
