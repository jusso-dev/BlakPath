import type { FeatureFlagKey } from './catalog';

export interface OperatorOrganisationSummary {
  readonly id: string;
  readonly legalName: string;
  readonly slug: string;
  readonly status: string;
  readonly hasAiGovernanceApproval: boolean;
}

export interface OperatorPlatformDefaultView {
  readonly key: FeatureFlagKey;
  readonly enabled: boolean;
  readonly hasStoredRow: boolean;
  readonly updatedAt: string | null;
}

export interface OperatorFeatureFlagOverrideView {
  readonly id: string;
  readonly key: FeatureFlagKey;
  readonly organisationId: string;
  readonly organisationName: string;
  readonly organisationSlug: string;
  readonly organisationStatus: string;
  readonly enabled: boolean;
  readonly hasAiGovernanceApproval: boolean;
  readonly updatedAt: string;
}

export interface OperatorFeatureFlagsSnapshot {
  readonly platformDefaults: readonly OperatorPlatformDefaultView[];
  readonly overrides: readonly OperatorFeatureFlagOverrideView[];
  readonly organisations: readonly OperatorOrganisationSummary[];
  readonly organisationsTruncated: boolean;
}
