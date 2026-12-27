import type { SeparationOfDutiesViolation } from './separation-of-duties';

export class RoleSeparationOfDutiesError extends Error {
  readonly violations: readonly SeparationOfDutiesViolation[];

  constructor(violations: readonly SeparationOfDutiesViolation[]) {
    super('This combination of permissions conflicts with separation of duties.');
    this.name = 'RoleSeparationOfDutiesError';
    this.violations = violations;
  }
}

export class RoleInUseError extends Error {
  constructor() {
    super(
      'This role cannot be deleted while it is assigned to members or referenced by organisation invitations.',
    );
    this.name = 'RoleInUseError';
  }
}

export class RoleSlugConflictError extends Error {
  constructor() {
    super('A role with that identifier already exists.');
    this.name = 'RoleSlugConflictError';
  }
}
