/**
 * Domain errors for platform-operator feature-flag administration.
 */

export class FeatureFlagGovernanceError extends Error {
  readonly code = 'AI_GOVERNANCE_REQUIRED';
  readonly status = 403;

  constructor() {
    super(
      'AI features can only be enabled by an organisation administrator with governance approval.',
    );
    this.name = 'FeatureFlagGovernanceError';
  }
}

export class FeatureFlagOrganisationNotFoundError extends Error {
  readonly code = 'ORGANISATION_NOT_FOUND';
  readonly status = 404;

  constructor() {
    super('Organisation not found.');
    this.name = 'FeatureFlagOrganisationNotFoundError';
  }
}
