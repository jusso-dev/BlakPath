'use client';

import { Lock, Pencil, Plus, ShieldCheck, Trash2 } from 'lucide-react';
import { useMemo, useState, type FormEvent } from 'react';
import { useRouter } from 'next/navigation';
import { StepUpDialog, useStepUp } from '@/components/auth/step-up-dialog';
import {
  SavedElsewhere,
  useSavedRevision,
} from '@/components/concurrency/saved-elsewhere';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  CUSTOM_ROLE_AVAILABLE_PERMISSIONS,
  evaluateRoleSeparationOfDuties,
} from '@/domains/roles/separation-of-duties';
import type { OrganisationRoleView } from '@/domains/roles/service';
import { responseNeedsStepUp, withStepUp } from '@/lib/auth/step-up-flow';
import { useHydrated } from '@/lib/hooks/use-hydrated';
import {
  PERMISSION_CATALOG,
  PERMISSION_CATEGORIES,
  type Permission,
  type PermissionCategory,
} from '@/lib/permissions/catalog';

const ROLE_SLUG_PATTERN = /^[a-z][a-z0-9-]{1,48}[a-z0-9]$/;

function slugifyName(name: string): string {
  let candidate = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  if (candidate && !/^[a-z]/.test(candidate)) {
    candidate = `role-${candidate}`;
  }
  return candidate.slice(0, 50).replace(/-+$/g, '');
}

/** Someone else changed the role after this person opened it. */
class RoleChangedError extends Error {}

/** Not allowed, or the role no longer exists: the server does not say which. */
class RoleRefusedError extends Error {}

/** The role as it is saved now, or null if it has been deleted. */
async function readRole(id: string): Promise<OrganisationRoleView | null> {
  const response = await fetch('/api/roles');
  if (!response.ok) throw new Error('Roles could not be read.');
  const body = (await response.json()) as { roles: OrganisationRoleView[] };
  return body.roles.find((role) => role.id === id) ?? null;
}

async function roleMutation(
  url: string,
  method: 'POST' | 'PATCH' | 'DELETE',
  body: unknown,
  reauthenticate: () => Promise<boolean>,
): Promise<void> {
  const init: RequestInit = {
    method,
    headers: { 'Content-Type': 'application/json' },
  };
  if (body !== undefined) init.body = JSON.stringify(body);

  let response: Response;
  try {
    response = await withStepUp(() => fetch(url, init), reauthenticate);
  } catch {
    throw new Error('That could not be saved. Check your connection and try again.');
  }

  if (response.ok) return;
  if (await responseNeedsStepUp(response)) {
    throw new Error('Confirm it is you to continue. You stay signed in.');
  }
  const payload = (await response.json().catch(() => null)) as {
    code?: string;
    error?: string;
  } | null;
  if (payload?.code === 'CONCURRENCY_CONFLICT') throw new RoleChangedError();
  if (payload?.code === 'ROLE_IN_USE') {
    throw new Error(
      'This role cannot be deleted while it is assigned to members or referenced by organisation invitations.',
    );
  }
  if (payload?.code === 'ROLE_SLUG_CONFLICT') {
    throw new Error('A role with that identifier already exists in this organisation.');
  }
  if (payload?.code === 'SEPARATION_OF_DUTIES') {
    throw new Error(
      'This combination of permissions conflicts with separation of duties.',
    );
  }
  if (response.status === 403) {
    throw new RoleRefusedError(
      'Your role does not allow that action, or the record is no longer available.',
    );
  }
  if (response.status === 400) {
    throw new Error(payload?.error ?? 'Check the role details and try again.');
  }
  throw new Error('That role change could not be saved. Refresh the page and try again.');
}

function categoryLabel(category: PermissionCategory): string {
  return category.replaceAll('-', ' ').replace(/\b\w/g, (letter) => letter.toUpperCase());
}

const PERMISSIONS_BY_CATEGORY = PERMISSION_CATEGORIES.map((category) => ({
  category,
  label: categoryLabel(category),
  items: CUSTOM_ROLE_AVAILABLE_PERMISSIONS.filter(
    (key) => PERMISSION_CATALOG[key].category === category,
  ).map((key) => PERMISSION_CATALOG[key]),
})).filter((group) => group.items.length > 0);

/**
 * Organisation custom role editor with live separation-of-duties validation.
 * Built-in system roles remain read-only; custom roles belong to this tenant.
 */
export function CustomRoleEditor({ roles }: { roles: readonly OrganisationRoleView[] }) {
  const router = useRouter();
  const hydrated = useHydrated();
  const stepUp = useStepUp();

  const [editingRoleId, setEditingRoleId] = useState<string | null>(null);
  /** The saved copy of the role being edited, as far as this page knows. */
  const [savedRole, setSavedRole] = useState<OrganisationRoleView | null>(null);
  const base = useSavedRevision(savedRole?.revision ?? '');
  const [formOpen, setFormOpen] = useState(false);
  const [name, setName] = useState('');
  const [slug, setSlug] = useState('');
  const [slugTouched, setSlugTouched] = useState(false);
  const [description, setDescription] = useState('');
  const [selectedPermissions, setSelectedPermissions] = useState<Permission[]>([]);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  const customRoles = useMemo(() => roles.filter((role) => !role.isSystem), [roles]);
  const systemRoles = useMemo(() => roles.filter((role) => role.isSystem), [roles]);
  const selectedSet = useMemo(() => new Set(selectedPermissions), [selectedPermissions]);
  const violations = useMemo(
    () => evaluateRoleSeparationOfDuties(selectedPermissions),
    [selectedPermissions],
  );

  function openCreateForm() {
    setEditingRoleId(null);
    setSavedRole(null);
    base.startFrom('');
    setName('');
    setSlug('');
    setSlugTouched(false);
    setDescription('');
    setSelectedPermissions([]);
    setError(null);
    setMessage(null);
    setFormOpen(true);
  }

  function openEditForm(role: OrganisationRoleView) {
    setEditingRoleId(role.id);
    setSavedRole(role);
    base.startFrom(role.revision);
    setName(role.name);
    setSlug(role.slug);
    setSlugTouched(true);
    setDescription(role.description ?? '');
    setSelectedPermissions([...role.permissions]);
    setError(null);
    setMessage(null);
    setFormOpen(true);
  }

  function closeForm() {
    setFormOpen(false);
    setEditingRoleId(null);
    setError(null);
    // The list may still show the role as it was before someone else changed it.
    const listed = roles.find((role) => role.id === savedRole?.id);
    if (base.refused || listed?.revision !== savedRole?.revision) router.refresh();
  }

  function togglePermission(key: Permission) {
    setSelectedPermissions((current) =>
      current.includes(key)
        ? current.filter((item) => item !== key)
        : [...current, key].sort(),
    );
  }

  async function onSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || violations.length > 0) return;
    if (!name.trim()) {
      setError('Enter a role name.');
      return;
    }
    const normalizedSlug = slug.trim().toLowerCase();
    if (!editingRoleId && !ROLE_SLUG_PATTERN.test(normalizedSlug)) {
      setError(
        'Role identifier must be 3–50 lowercase letters, numbers, or hyphens, starting with a letter and ending with a letter or number.',
      );
      return;
    }
    if (selectedPermissions.length === 0) {
      setError('Select at least one permission for this role.');
      return;
    }

    setBusy(true);
    setError(null);
    setMessage(null);
    try {
      if (editingRoleId) {
        await roleMutation(
          `/api/roles/${editingRoleId}`,
          'PATCH',
          {
            name: name.trim(),
            description: description.trim() ? description.trim() : null,
            permissions: selectedPermissions,
            seenRevision: base.seenRevision,
          },
          () => stepUp.request(),
        );
        setMessage(`Updated custom role "${name.trim()}".`);
      } else {
        await roleMutation(
          '/api/roles',
          'POST',
          {
            slug: normalizedSlug,
            name: name.trim(),
            ...(description.trim() ? { description: description.trim() } : {}),
            permissions: selectedPermissions,
          },
          () => stepUp.request(),
        );
        setMessage(`Created custom role "${name.trim()}".`);
      }
      setFormOpen(false);
      setEditingRoleId(null);
      router.refresh();
    } catch (caught) {
      const changed = caught instanceof RoleChangedError;
      if (editingRoleId && (changed || caught instanceof RoleRefusedError)) {
        const latest = await readRole(editingRoleId).catch(() => undefined);
        if (latest === null) {
          setError('Someone else has deleted this role.');
          return;
        }
        if (changed) {
          base.refuse();
          if (latest) setSavedRole(latest);
          else setError('The newer role could not be loaded. Save again to retry.');
          return;
        }
      }
      setError(
        caught instanceof Error
          ? caught.message
          : 'We could not save that role. Please try again.',
      );
    } finally {
      setBusy(false);
    }
  }

  async function onDelete(role: OrganisationRoleView) {
    if (busy) return;
    setBusy(true);
    setError(null);
    setMessage(null);
    try {
      await roleMutation(`/api/roles/${role.id}`, 'DELETE', undefined, () =>
        stepUp.request(),
      );
      setConfirmDeleteId(null);
      if (editingRoleId === role.id) closeForm();
      setMessage(`Deleted custom role "${role.name}".`);
      router.refresh();
    } catch (caught) {
      setError(
        caught instanceof Error
          ? caught.message
          : 'We could not delete that role. Please try again.',
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <section aria-labelledby="custom-roles-heading" className="flex flex-col gap-5 pt-4">
      <StepUpDialog open={stepUp.open} onFinish={stepUp.finish} />

      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 id="custom-roles-heading" className="text-xl font-semibold tracking-tight">
            Roles and permissions
          </h2>
          <p className="text-muted-foreground mt-1 max-w-2xl text-sm">
            Create custom roles tailored to your organisation. Separation-of-duties rules
            prevent mixing administration with case evidence, committee decisions, or
            certificate signing. Built-in system roles remain read-only.
          </p>
        </div>
        {!formOpen ? (
          <Button
            type="button"
            size="sm"
            disabled={!hydrated || busy}
            onClick={openCreateForm}
          >
            <Plus className="size-4" aria-hidden="true" />
            New custom role
          </Button>
        ) : null}
      </div>

      {error ? (
        <Alert tone="destructive" role="alert" title="Role change could not be saved">
          {error}
        </Alert>
      ) : null}
      {message ? (
        <Alert role="status" title="Roles updated">
          {message}
        </Alert>
      ) : null}

      {formOpen ? (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">
              {editingRoleId ? 'Edit custom role' : 'Create custom role'}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <form
              onSubmit={onSubmit}
              aria-label={editingRoleId ? 'Edit custom role' : 'Create custom role'}
              className="flex flex-col gap-5"
            >
              <div className="grid gap-4 sm:grid-cols-2">
                <div className="grid gap-1.5">
                  <Label htmlFor="custom-role-name">Role name</Label>
                  <Input
                    id="custom-role-name"
                    value={name}
                    maxLength={80}
                    required
                    disabled={busy}
                    placeholder="e.g. Community Liaison"
                    onChange={(event) => {
                      const nextName = event.target.value;
                      setName(nextName);
                      if (!editingRoleId && !slugTouched) {
                        setSlug(slugifyName(nextName));
                      }
                    }}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="custom-role-slug">Role identifier</Label>
                  <Input
                    id="custom-role-slug"
                    value={slug}
                    maxLength={50}
                    required
                    disabled={busy || Boolean(editingRoleId)}
                    placeholder="e.g. community-liaison"
                    autoCapitalize="none"
                    spellCheck={false}
                    onChange={(event) => {
                      setSlugTouched(true);
                      setSlug(event.target.value);
                    }}
                  />
                  <p className="text-muted-foreground text-xs">
                    Lowercase letters, numbers, and hyphens (3–50 characters).
                  </p>
                </div>
              </div>

              <div className="grid gap-1.5">
                <Label htmlFor="custom-role-description">Description (optional)</Label>
                <Input
                  id="custom-role-description"
                  value={description}
                  maxLength={300}
                  disabled={busy}
                  placeholder="Describe when to assign this role in your organisation."
                  onChange={(event) => setDescription(event.target.value)}
                />
              </div>

              {violations.length > 0 ? (
                <Alert
                  tone="destructive"
                  role="alert"
                  title="Separation-of-duties conflict"
                >
                  <ul className="list-disc space-y-1 pl-4 text-sm">
                    {violations.map((violation) => (
                      <li key={violation.rule}>{violation.message}</li>
                    ))}
                  </ul>
                </Alert>
              ) : null}

              <div className="flex flex-col gap-4">
                <div className="flex items-baseline justify-between gap-2">
                  <h3 className="text-sm font-semibold">
                    Permissions ({selectedPermissions.length} selected)
                  </h3>
                  <p className="text-muted-foreground text-xs">
                    All permissions gate human actions; none allow automated decisions.
                  </p>
                </div>
                <div className="grid gap-4 md:grid-cols-2">
                  {PERMISSIONS_BY_CATEGORY.map((group) => (
                    <fieldset
                      key={group.category}
                      className="border-border flex flex-col gap-2 rounded-lg border p-3"
                    >
                      <legend className="px-1 text-xs font-semibold tracking-wide uppercase">
                        {group.label}
                      </legend>
                      {group.items.map((item) => {
                        const checked = selectedSet.has(item.key);
                        const inputId = `role-perm-${item.key}`;
                        return (
                          <label
                            key={item.key}
                            htmlFor={inputId}
                            className="flex items-start gap-2 text-sm"
                          >
                            <input
                              id={inputId}
                              type="checkbox"
                              checked={checked}
                              disabled={!hydrated || busy}
                              onChange={() => togglePermission(item.key)}
                              className="border-input text-primary focus-visible:ring-ring mt-0.5 size-4 shrink-0 rounded"
                            />
                            <span className="min-w-0">
                              <span className="block font-mono text-xs font-medium">
                                {item.key}
                              </span>
                              <span className="text-muted-foreground block text-xs">
                                {item.description}
                              </span>
                            </span>
                          </label>
                        );
                      })}
                    </fieldset>
                  ))}
                </div>
              </div>

              {savedRole && base.refused ? (
                <SavedElsewhere
                  what="role"
                  overtaken={base.overtaken}
                  saving={busy}
                  onDiscard={() => openEditForm(savedRole)}
                >
                  <p>
                    {savedRole.name}
                    {savedRole.description ? `: ${savedRole.description}` : ''}
                  </p>
                  <PermissionDifference
                    label="Permissions yours would add"
                    keys={selectedPermissions.filter(
                      (key) => !savedRole.permissions.includes(key),
                    )}
                  />
                  <PermissionDifference
                    label="Permissions yours would remove"
                    keys={savedRole.permissions.filter((key) => !selectedSet.has(key))}
                  />
                </SavedElsewhere>
              ) : null}

              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="submit"
                  size="sm"
                  disabled={
                    !hydrated ||
                    busy ||
                    violations.length > 0 ||
                    selectedPermissions.length === 0
                  }
                >
                  {busy
                    ? 'Saving…'
                    : base.overtaken
                      ? 'Replace the saved role with mine'
                      : editingRoleId
                        ? 'Save role changes'
                        : 'Create custom role'}
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  disabled={busy}
                  onClick={closeForm}
                >
                  Cancel
                </Button>
              </div>
            </form>
          </CardContent>
        </Card>
      ) : null}

      <div className="flex flex-col gap-3">
        <h3 className="text-base font-semibold">Custom roles ({customRoles.length})</h3>
        {customRoles.length === 0 ? (
          <Card>
            <CardContent className="text-muted-foreground py-5 text-sm">
              No custom roles yet. Use built-in roles below or create a custom role for
              your organisation.
            </CardContent>
          </Card>
        ) : (
          <ul className="border-border divide-border divide-y rounded-lg border">
            {customRoles.map((role) => (
              <li
                key={role.id}
                className="flex flex-col gap-3 px-4 py-4 sm:flex-row sm:items-start sm:justify-between"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-semibold">{role.name}</span>
                    <span className="text-muted-foreground font-mono text-xs">
                      {role.slug}
                    </span>
                    <Badge tone="info" icon={ShieldCheck}>
                      {role.permissions.length}{' '}
                      {role.permissions.length === 1 ? 'permission' : 'permissions'}
                    </Badge>
                    <span className="text-muted-foreground text-xs">
                      {role.memberCount} {role.memberCount === 1 ? 'member' : 'members'}
                    </span>
                  </div>
                  {role.description ? (
                    <p className="text-muted-foreground mt-1 text-sm">
                      {role.description}
                    </p>
                  ) : null}
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={!hydrated || busy}
                    onClick={() => openEditForm(role)}
                  >
                    <Pencil className="size-3.5" aria-hidden="true" />
                    Edit
                  </Button>
                  {confirmDeleteId === role.id ? (
                    <>
                      <Button
                        type="button"
                        size="sm"
                        variant="destructive"
                        disabled={!hydrated || busy}
                        onClick={() => void onDelete(role)}
                      >
                        Confirm delete
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={busy}
                        onClick={() => setConfirmDeleteId(null)}
                      >
                        Keep
                      </Button>
                    </>
                  ) : (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={!hydrated || busy || role.memberCount > 0}
                      title={
                        role.memberCount > 0
                          ? 'Reassign members before deleting this role'
                          : undefined
                      }
                      onClick={() => setConfirmDeleteId(role.id)}
                    >
                      <Trash2 className="size-3.5" aria-hidden="true" />
                      Delete
                    </Button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
      </div>

      <details className="border-border rounded-lg border p-4">
        <summary className="cursor-pointer text-sm font-semibold">
          Built-in system roles ({systemRoles.length} read-only)
        </summary>
        <ul className="divide-border mt-3 divide-y">
          {systemRoles.map((role) => (
            <li
              key={role.id}
              className="flex flex-wrap items-baseline justify-between gap-2 py-2.5 text-sm"
            >
              <div>
                <span className="inline-flex items-center gap-1.5 font-medium">
                  <Lock className="text-muted-foreground size-3.5" aria-hidden="true" />
                  {role.name}
                </span>
                {role.description ? (
                  <p className="text-muted-foreground text-xs">{role.description}</p>
                ) : null}
              </div>
              <span className="text-muted-foreground text-xs">
                {role.permissions.length} permissions · {role.memberCount}{' '}
                {role.memberCount === 1 ? 'member' : 'members'}
              </span>
            </li>
          ))}
        </ul>
      </details>
    </section>
  );
}

function PermissionDifference({
  label,
  keys,
}: {
  label: string;
  keys: readonly Permission[];
}) {
  return (
    <p>
      {label}:{' '}
      {keys.length === 0 ? 'none' : <span className="font-mono">{keys.join(', ')}</span>}
    </p>
  );
}
