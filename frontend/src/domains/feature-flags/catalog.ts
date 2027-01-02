/**
 * Pure feature-flag catalogue. Zero database or server imports so client
 * operator screens can share definitions and governance rules safely.
 *
 * PRODUCT INVARIANT: No feature flag may ever enable software scoring,
 * ranking, prediction, or automated determination of Aboriginality.
 */

export const FEATURE_FLAG_KEYS = ['calendar-resource-hard-block', 'aiFeatures'] as const;

export type FeatureFlagKey = (typeof FEATURE_FLAG_KEYS)[number];

export interface FeatureFlagDefinition {
  readonly key: FeatureFlagKey;
  readonly label: string;
  readonly description: string;
  readonly defaultEnabled: boolean;
  /** Whether a platform operator may switch this flag ON. */
  readonly operatorCanEnable: boolean;
  /** Whether a platform-wide default toggle is supported. */
  readonly supportsPlatformDefault: boolean;
  readonly governanceNote: string | null;
}

export const FEATURE_FLAG_CATALOG: readonly FeatureFlagDefinition[] = [
  {
    key: 'calendar-resource-hard-block',
    label: 'Calendar resource hard-block',
    description:
      'Reject overlapping room or resource bookings with HTTP 409 instead of returning a warning.',
    defaultEnabled: false,
    operatorCanEnable: true,
    supportsPlatformDefault: true,
    governanceNote: null,
  },
  {
    key: 'aiFeatures',
    label: 'External AI / MCP tools',
    description:
      'Controls read-only external tool access when an organisation also holds a recorded governance approval. BlakPath never scores, ranks, predicts, or decides Aboriginality.',
    defaultEnabled: false,
    operatorCanEnable: false,
    supportsPlatformDefault: false,
    governanceNote:
      'Platform operators may inspect status or switch this flag off as an emergency safety control, but only an organisation administrator with step-up authentication and a recorded governance approval can enable it.',
  },
] as const;

export function getFeatureFlagDefinition(key: FeatureFlagKey): FeatureFlagDefinition {
  const found = FEATURE_FLAG_CATALOG.find((item) => item.key === key);
  if (!found) {
    throw new Error(`Unknown feature flag: ${key}`);
  }
  return found;
}

/**
 * Pure governance check for platform-operator feature-flag updates.
 *
 * `aiFeatures` can NEVER be enabled by a platform operator (platform-wide or
 * per-organisation); operators may only disable it as a safety kill switch.
 */
export function operatorCanSetFlag(
  key: FeatureFlagKey,
  organisationId: string | null,
  enabled: boolean,
): boolean {
  const def = getFeatureFlagDefinition(key);
  if (enabled && !def.operatorCanEnable) return false;
  if (organisationId === null && enabled && !def.supportsPlatformDefault) return false;
  return true;
}
