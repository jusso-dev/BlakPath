import { z } from 'zod';
import { isPermission, type Permission } from '@/lib/permissions/catalog';
import { isSystemRoleSlug } from '@/lib/permissions/roles';

const permissionKeySchema = z
  .string()
  .refine((value): value is Permission => isPermission(value), {
    message: 'Unknown permission key.',
  });

const customRoleSlugSchema = z
  .string()
  .trim()
  .toLowerCase()
  .regex(/^[a-z][a-z0-9-]{1,48}[a-z0-9]$/, {
    message:
      'Use 3 to 50 lowercase letters, numbers, or hyphens, starting with a letter.',
  })
  .refine((slug) => !isSystemRoleSlug(slug), {
    message: 'Built-in system role identifiers cannot be reused.',
  });

const rolePermissionsListSchema = z
  .array(permissionKeySchema)
  .min(1, 'Select at least one permission.')
  .max(40, 'A role can hold at most 40 permissions.')
  .transform((keys) => [...new Set(keys)].sort() as Permission[]);

export const createCustomRoleSchema = z.object({
  slug: customRoleSlugSchema,
  name: z.string().trim().min(1).max(80),
  description: z.string().trim().max(300).optional(),
  permissions: rolePermissionsListSchema,
});
export type CreateCustomRoleInput = z.input<typeof createCustomRoleSchema>;

export const updateCustomRoleSchema = z
  .object({
    name: z.string().trim().min(1).max(80).optional(),
    description: z.string().trim().max(300).nullable().optional(),
    permissions: rolePermissionsListSchema.optional(),
    /** `revision` of the role being edited. Refused if it has changed since. */
    seenRevision: z.string().max(64).optional(),
  })
  .refine(
    (value) =>
      value.name !== undefined ||
      value.description !== undefined ||
      value.permissions !== undefined,
    { message: 'Provide at least one field to update.' },
  );
export type UpdateCustomRoleInput = z.input<typeof updateCustomRoleSchema>;
