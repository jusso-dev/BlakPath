'use client';

import { useState, type FormEvent } from 'react';
import { ShieldAlert, ToggleLeft, ToggleRight } from 'lucide-react';
import { StepUpDialog, useStepUp } from '@/components/auth/step-up-dialog';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  FEATURE_FLAG_CATALOG,
  getFeatureFlagDefinition,
  operatorCanSetFlag,
  type FeatureFlagKey,
} from '@/domains/feature-flags/catalog';
import type { OperatorFeatureFlagsSnapshot } from '@/domains/feature-flags/service';
import { withStepUp } from '@/lib/auth/step-up-flow';
import { useHydrated } from '@/lib/hooks/use-hydrated';

async function readError(response: Response): Promise<string> {
  if (response.status === 401) return 'Sign in again to confirm this action.';
  const payload = (await response.json().catch(() => null)) as { error?: string } | null;
  return payload?.error ?? 'That feature-flag change could not be saved.';
}

/**
 * Platform operator feature-flag console.
 *
 * Manages platform defaults and per-organisation overrides with step-up
 * authentication. Enforces the governance boundary in the UI as well as the
 * API: operators may inspect or switch `aiFeatures` off, never on.
 */
export function OperatorFeatureFlagsAdmin({
  initial,
}: {
  initial: OperatorFeatureFlagsSnapshot;
}) {
  const [snapshot, setSnapshot] = useState<OperatorFeatureFlagsSnapshot>(initial);
  const [orgQueryInput, setOrgQueryInput] = useState<string>('');
  const [activeOrgQuery, setActiveOrgQuery] = useState<string>('');
  const [selectedOrgId, setSelectedOrgId] = useState<string>(
    initial.organisations[0]?.id ?? '',
  );
  const [selectedKey, setSelectedKey] = useState<FeatureFlagKey>(
    'calendar-resource-hard-block',
  );
  const [selectedEnabled, setSelectedEnabled] = useState<'true' | 'false'>('true');
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);

  const hydrated = useHydrated();
  const stepUp = useStepUp();
  const reauthenticate = () => stepUp.request();
  const locked = !hydrated || busy !== null;

  const selectedDef = getFeatureFlagDefinition(selectedKey);
  const canEnableSelected = operatorCanSetFlag(selectedKey, selectedOrgId || null, true);

  function endpointForQuery(query: string): string {
    return query
      ? `/api/admin/feature-flags?q=${encodeURIComponent(query)}`
      : '/api/admin/feature-flags';
  }

  function applySnapshot(next: OperatorFeatureFlagsSnapshot) {
    setSnapshot(next);
    if (!next.organisations.some((org) => org.id === selectedOrgId)) {
      setSelectedOrgId(next.organisations[0]?.id ?? '');
    }
  }

  function onFlagKeyChange(nextKey: FeatureFlagKey) {
    setSelectedKey(nextKey);
    if (!getFeatureFlagDefinition(nextKey).operatorCanEnable) {
      setSelectedEnabled('false');
    }
  }

  async function filterOrganisations(nextQuery: string) {
    const trimmed = nextQuery.trim();
    setBusy('filter-orgs');
    setError(null);
    try {
      const response = await fetch(endpointForQuery(trimmed));
      if (!response.ok) {
        setError(await readError(response));
        return;
      }
      const next = (await response.json()) as OperatorFeatureFlagsSnapshot;
      setActiveOrgQuery(trimmed);
      applySnapshot(next);
    } catch {
      setError('Could not load organisations.');
    } finally {
      setBusy(null);
    }
  }

  async function applyFlag(
    actionKey: string,
    payload: { key: FeatureFlagKey; organisationId: string | null; enabled: boolean },
    successText: string,
  ) {
    setBusy(actionKey);
    setError(null);
    setStatusMessage(null);
    try {
      const response = await withStepUp(
        () =>
          fetch(endpointForQuery(activeOrgQuery), {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload),
          }),
        reauthenticate,
      );
      if (!response.ok) {
        setError(await readError(response));
        return;
      }
      const data = (await response.json()) as {
        snapshot: OperatorFeatureFlagsSnapshot;
      };
      applySnapshot(data.snapshot);
      setStatusMessage(successText);
    } catch {
      setError('That feature-flag change could not be saved.');
    } finally {
      setBusy(null);
    }
  }

  async function clearOverride(
    key: FeatureFlagKey,
    organisationId: string | null,
    orgName: string,
    successText?: string,
  ) {
    setBusy(`clear:${organisationId ?? 'platform'}:${key}`);
    setError(null);
    setStatusMessage(null);
    try {
      const response = await withStepUp(
        () =>
          fetch(endpointForQuery(activeOrgQuery), {
            method: 'DELETE',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ key, organisationId }),
          }),
        reauthenticate,
      );
      if (!response.ok) {
        setError(await readError(response));
        return;
      }
      const data = (await response.json()) as {
        snapshot: OperatorFeatureFlagsSnapshot;
      };
      applySnapshot(data.snapshot);
      setStatusMessage(
        successText ??
          `Cleared ${getFeatureFlagDefinition(key).label} override for ${orgName}.`,
      );
    } catch {
      setError('Could not clear that override.');
    } finally {
      setBusy(null);
    }
  }

  async function onSubmitOverride(event: FormEvent) {
    event.preventDefault();
    if (!selectedOrgId) {
      setError('Select an organisation first.');
      return;
    }
    const enabled = selectedEnabled === 'true';
    if (!operatorCanSetFlag(selectedKey, selectedOrgId, enabled)) {
      setError(
        'AI features can only be enabled by an organisation administrator with governance approval.',
      );
      return;
    }
    const org = snapshot.organisations.find((item) => item.id === selectedOrgId);
    const orgLabel = org?.legalName ?? selectedOrgId;
    await applyFlag(
      'override-form',
      { key: selectedKey, organisationId: selectedOrgId, enabled },
      `Set ${selectedDef.label} to ${enabled ? 'enabled' : 'disabled'} for ${orgLabel}.`,
    );
  }

  return (
    <div className="grid gap-6">
      {error ? (
        <Alert tone="destructive" role="alert" title="Change not applied">
          {error}
        </Alert>
      ) : null}
      {statusMessage ? (
        <Alert tone="success" role="status" title="Feature flag updated">
          {statusMessage}
        </Alert>
      ) : null}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">Platform defaults</CardTitle>
        </CardHeader>
        <CardContent>
          <ul className="divide-border divide-y">
            {FEATURE_FLAG_CATALOG.map((def) => {
              const current = snapshot.platformDefaults.find(
                (item) => item.key === def.key,
              );
              const enabled = current?.enabled ?? def.defaultEnabled;
              const hasStoredRow = current?.hasStoredRow ?? false;
              const nextEnabled = !enabled;
              const canToggle = operatorCanSetFlag(def.key, null, nextEnabled);
              const isEmergencyDisabled =
                !def.operatorCanEnable && hasStoredRow && !enabled;
              const actionKey = `platform:${def.key}`;
              const clearPlatformKey = `clear:platform:${def.key}`;
              return (
                <li
                  key={def.key}
                  className="flex flex-col gap-3 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:justify-between"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">{def.label}</span>
                      <code className="bg-surface-muted rounded px-1.5 py-0.5 text-xs">
                        {def.key}
                      </code>
                      <Badge
                        tone={
                          isEmergencyDisabled
                            ? 'destructive'
                            : enabled
                              ? 'success'
                              : 'neutral'
                        }
                        icon={enabled ? ToggleRight : ToggleLeft}
                      >
                        {isEmergencyDisabled
                          ? 'Emergency disabled platform-wide'
                          : enabled
                            ? 'Enabled'
                            : 'Disabled'}
                      </Badge>
                    </div>
                    <p className="text-muted-foreground text-sm">{def.description}</p>
                    {def.governanceNote ? (
                      <p className="text-muted-foreground flex items-start gap-1.5 text-xs">
                        <ShieldAlert
                          className="mt-0.5 size-3.5 shrink-0"
                          aria-hidden="true"
                        />
                        <span>{def.governanceNote}</span>
                      </p>
                    ) : null}
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-2">
                    {canToggle ? (
                      <Button
                        type="button"
                        size="sm"
                        variant={enabled ? 'outline' : 'secondary'}
                        disabled={locked}
                        onClick={() =>
                          void applyFlag(
                            actionKey,
                            { key: def.key, organisationId: null, enabled: nextEnabled },
                            `Platform default for ${def.label} set to ${nextEnabled ? 'enabled' : 'disabled'}.`,
                          )
                        }
                      >
                        {busy === actionKey
                          ? 'Saving…'
                          : enabled
                            ? 'Disable default'
                            : 'Enable default'}
                      </Button>
                    ) : isEmergencyDisabled ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={locked}
                        onClick={() =>
                          void clearOverride(
                            def.key,
                            null,
                            'platform default',
                            `Lifted platform-wide emergency disable for ${def.label}. Organisations remain opt-in only.`,
                          )
                        }
                      >
                        {busy === clearPlatformKey
                          ? 'Lifting…'
                          : 'Lift emergency disable'}
                      </Button>
                    ) : (
                      <>
                        <span className="text-muted-foreground text-xs">
                          Tenant opt-in only
                        </span>
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          disabled={locked}
                          onClick={() =>
                            void applyFlag(
                              actionKey,
                              { key: def.key, organisationId: null, enabled: false },
                              `Emergency disabled ${def.label} across all organisations.`,
                            )
                          }
                        >
                          {busy === actionKey ? 'Saving…' : 'Emergency disable all'}
                        </Button>
                      </>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">Set an organisation override</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4">
          <form
            onSubmit={(event) => {
              event.preventDefault();
              void filterOrganisations(orgQueryInput);
            }}
            className="flex flex-wrap items-end gap-2"
          >
            <div className="grid min-w-[14rem] flex-1 gap-1.5">
              <Label htmlFor="ff-org-filter">Filter organisations</Label>
              <Input
                id="ff-org-filter"
                value={orgQueryInput}
                disabled={locked}
                placeholder="Search by legal name or slug"
                onChange={(event) => setOrgQueryInput(event.target.value)}
              />
            </div>
            <Button type="submit" size="sm" variant="outline" disabled={locked}>
              {busy === 'filter-orgs' ? 'Searching…' : 'Filter'}
            </Button>
            {activeOrgQuery ? (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={locked}
                onClick={() => {
                  setOrgQueryInput('');
                  void filterOrganisations('');
                }}
              >
                Clear filter
              </Button>
            ) : null}
          </form>

          {snapshot.organisationsTruncated ? (
            <p className="text-muted-foreground text-xs">
              Showing the first 500 matching organisations. Filter by legal name or slug
              to locate another organisation.
            </p>
          ) : null}

          {snapshot.organisations.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {activeOrgQuery
                ? `No organisations match "${activeOrgQuery}".`
                : 'No organisations are provisioned yet.'}
            </p>
          ) : (
            <form
              onSubmit={(event) => void onSubmitOverride(event)}
              className="grid gap-4"
            >
              <div className="grid gap-4 sm:grid-cols-3">
                <div className="grid gap-2">
                  <Label htmlFor="ff-org">Organisation</Label>
                  <select
                    id="ff-org"
                    value={selectedOrgId}
                    disabled={locked}
                    onChange={(event) => setSelectedOrgId(event.target.value)}
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    {snapshot.organisations.map((org) => (
                      <option key={org.id} value={org.id}>
                        {org.legalName} ({org.status})
                      </option>
                    ))}
                  </select>
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="ff-key">Feature flag</Label>
                  <select
                    id="ff-key"
                    value={selectedKey}
                    disabled={locked}
                    onChange={(event) =>
                      onFlagKeyChange(event.target.value as FeatureFlagKey)
                    }
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    {FEATURE_FLAG_CATALOG.map((def) => (
                      <option key={def.key} value={def.key}>
                        {def.label}
                      </option>
                    ))}
                  </select>
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="ff-state">Override state</Label>
                  <select
                    id="ff-state"
                    value={selectedEnabled}
                    disabled={locked}
                    onChange={(event) =>
                      setSelectedEnabled(event.target.value as 'true' | 'false')
                    }
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    {canEnableSelected ? <option value="true">Enabled</option> : null}
                    <option value="false">Disabled</option>
                  </select>
                </div>
              </div>

              {!canEnableSelected ? (
                <p className="text-muted-foreground text-xs">
                  Operators can only switch External AI / MCP tools off. Turning it on
                  requires an organisation administrator with governance approval.
                </p>
              ) : null}

              <div>
                <Button type="submit" disabled={locked || !selectedOrgId}>
                  {busy === 'override-form' ? 'Saving…' : 'Save override'}
                </Button>
              </div>
            </form>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">Active organisation overrides</CardTitle>
        </CardHeader>
        <CardContent>
          {snapshot.overrides.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              No organisation overrides are set. Every organisation inherits the platform
              defaults.
            </p>
          ) : (
            <ul className="divide-border divide-y">
              {snapshot.overrides.map((item) => {
                const def = getFeatureFlagDefinition(item.key);
                const disableKey = `disable:${item.organisationId}:${item.key}`;
                const clearKey = `clear:${item.organisationId}:${item.key}`;
                return (
                  <li
                    key={item.id}
                    className="flex flex-col gap-3 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-center sm:justify-between"
                  >
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium">{item.organisationName}</span>
                        <span className="text-muted-foreground text-xs">
                          ({item.organisationSlug} · {item.organisationStatus})
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-2 text-sm">
                        <span>{def.label}</span>
                        <Badge
                          tone={item.enabled ? 'success' : 'neutral'}
                          icon={item.enabled ? ToggleRight : ToggleLeft}
                        >
                          {item.enabled ? 'Enabled' : 'Disabled'}
                        </Badge>
                        {item.key === 'aiFeatures' ? (
                          <span className="text-muted-foreground text-xs">
                            {item.hasAiGovernanceApproval
                              ? 'Governance approval recorded'
                              : 'No governance approval recorded'}
                          </span>
                        ) : null}
                      </div>
                    </div>
                    <div className="flex shrink-0 flex-wrap gap-2">
                      {item.enabled ? (
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          disabled={locked}
                          onClick={() =>
                            void applyFlag(
                              disableKey,
                              {
                                key: item.key,
                                organisationId: item.organisationId,
                                enabled: false,
                              },
                              `Disabled ${def.label} for ${item.organisationName}.`,
                            )
                          }
                        >
                          {busy === disableKey ? 'Saving…' : 'Disable'}
                        </Button>
                      ) : null}
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={locked}
                        onClick={() =>
                          void clearOverride(
                            item.key,
                            item.organisationId,
                            item.organisationName,
                          )
                        }
                      >
                        {busy === clearKey ? 'Clearing…' : 'Clear override'}
                      </Button>
                    </div>
                  </li>
                );
              })}
            </ul>
          )}
        </CardContent>
      </Card>

      <StepUpDialog open={stepUp.open} onFinish={stepUp.finish} />
    </div>
  );
}
