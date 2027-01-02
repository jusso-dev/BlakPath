import type { Permission } from '@/lib/permissions/catalog';

export interface OrganisationRoleView {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly description: string | null;
  readonly isSystem: boolean;
  readonly permissions: readonly Permission[];
  readonly memberCount: number;
  /** Names this saved copy of what the editor changes. Members do not affect it. */
  readonly revision: string;
}
