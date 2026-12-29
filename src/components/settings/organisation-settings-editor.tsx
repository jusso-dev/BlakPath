'use client';

import { useState } from 'react';
import {
  SavedElsewhere,
  useSavedRevision,
} from '@/components/concurrency/saved-elsewhere';
import { OrganisationDomainsPanel } from '@/components/settings/organisation-domains-panel';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { useHydrated } from '@/lib/hooks/use-hydrated';
import type {
  OrganisationDomainView,
  OrganisationSettingsView,
  SettingsField,
} from '@/domains/organisation-settings';

type Notice = { tone: 'ok' | 'err'; text: string } | null;

export interface ReadinessChecklistView {
  readonly items: ReadonlyArray<{
    readonly key: string;
    readonly label: string;
    readonly complete: boolean;
  }>;
}

/** For a row added in the browser. Rows the server also draws are numbered. */
function newId(): string {
  return globalThis.crypto.randomUUID();
}

interface SettingsResponse {
  code?: unknown;
  error?: unknown;
  organisationId?: unknown;
  settings?: OrganisationSettingsView;
}

/** A section can be started again from the saved copy, dropping unsaved edits. */
interface SectionProps<F extends SettingsField> {
  /** The organisation these settings belong to. */
  organisationId: string;
  initial: OrganisationSettingsView[F];
  onDiscard: (saved: OrganisationSettingsView[F]) => void;
}

/**
 * Saving one section. Sends the value the page started from, so a save made
 * from an out-of-date page is refused, not written over someone else's.
 *
 * After a refusal only the settings are read again. Reloading the page could
 * fail for an unrelated reason and lose the unsaved edits in every section.
 */
function useSettingSave<F extends SettingsField>(
  field: F,
  { organisationId, initial, onDiscard }: SectionProps<F>,
) {
  const [saved, setSaved] = useState(initial);
  const base = useSavedRevision(JSON.stringify(saved));
  const [pending, setPending] = useState(false);
  const [notice, setNotice] = useState<Notice>(null);

  /** Returns whether the saved copy could be read. */
  async function readSaved(): Promise<boolean> {
    const response = await fetch('/api/organisation-settings');
    const body = (await response.json().catch(() => null)) as SettingsResponse | null;
    // Another organisation's settings are not a newer copy of these.
    if (!response.ok || !body?.settings || body.organisationId !== organisationId) {
      return false;
    }
    setSaved(body.settings[field]);
    return true;
  }

  async function save(value: unknown) {
    setPending(true);
    setNotice(null);
    try {
      const response = await fetch('/api/organisation-settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          field,
          value,
          expected: JSON.parse(base.seenRevision) as unknown,
          organisationId,
        }),
      });
      const body = (await response.json().catch(() => null)) as SettingsResponse | null;
      if (response.ok) {
        if (body?.settings) {
          setSaved(body.settings[field]);
          base.startFrom(JSON.stringify(body.settings[field]));
        }
        setNotice({ tone: 'ok', text: 'Saved.' });
        return;
      }
      if (body?.code === 'CONCURRENCY_CONFLICT') {
        base.refuse();
        if (!(await readSaved().catch(() => false))) {
          setNotice({
            tone: 'err',
            text: 'The newer copy could not be loaded. Save again to retry.',
          });
        }
        return;
      }
      setNotice({ tone: 'err', text: saveError(response.status, body) });
    } catch {
      setNotice({ tone: 'err', text: 'Could not save. Try again.' });
    } finally {
      setPending(false);
    }
  }

  return {
    base,
    saved,
    pending,
    notice,
    setNotice,
    save,
    discard: () => onDiscard(saved),
  };
}

function saveError(status: number, body: SettingsResponse | null): string {
  if (status === 403) return 'No permission for that action.';
  if (status === 400 && body?.error === 'Invalid request') {
    return 'Check the fields and try again.';
  }
  if (body?.code === 'ORGANISATION_CHANGED' && typeof body.error === 'string') {
    return body.error;
  }
  return 'Could not save. Try again.';
}

function NoticeLine({ notice }: { notice: Notice }) {
  if (!notice) return null;
  return (
    <p
      role={notice.tone === 'err' ? 'alert' : 'status'}
      className={notice.tone === 'err' ? 'text-destructive text-sm' : 'text-sm'}
    >
      {notice.text}
    </p>
  );
}

function Section({
  id,
  title,
  description,
  children,
}: {
  id: string;
  title: string;
  description: string;
  children: React.ReactNode;
}) {
  return (
    <section className="border-border rounded-lg border p-4 sm:p-5" aria-labelledby={id}>
      <h2 id={id} className="text-lg font-semibold">
        {title}
      </h2>
      <p className="text-muted-foreground mt-1 text-sm">{description}</p>
      <div className="mt-4 flex flex-col gap-4">{children}</div>
    </section>
  );
}

function SaveBar({
  saving,
  saved,
  onSave,
}: {
  saving: Pick<
    ReturnType<typeof useSettingSave>,
    'base' | 'pending' | 'notice' | 'discard'
  >;
  /** The saved copy, one line each, for when someone else has changed it. */
  saved: ReadonlyArray<string | undefined>;
  onSave: () => void;
}) {
  const hydrated = useHydrated();
  const { base, pending, notice, discard } = saving;
  const lines = saved.filter((line) => line !== undefined);
  return (
    <>
      {base.refused ? (
        <SavedElsewhere
          what="section"
          overtaken={base.overtaken}
          saving={pending}
          onDiscard={discard}
        >
          {lines.length === 0 ? <p>Nothing is saved here.</p> : null}
          {lines.map((line, index) => (
            <p key={index} className="whitespace-pre-wrap">
              {line}
            </p>
          ))}
        </SavedElsewhere>
      ) : null}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" size="sm" disabled={!hydrated || pending} onClick={onSave}>
          {pending
            ? 'Saving…'
            : base.overtaken
              ? 'Replace the saved section with mine'
              : 'Save'}
        </Button>
        <NoticeLine notice={notice} />
      </div>
    </>
  );
}

function AddRowButton({
  onClick,
  children,
}: {
  onClick: () => void;
  children: React.ReactNode;
}) {
  const hydrated = useHydrated();
  return (
    <Button
      type="button"
      size="sm"
      variant="outline"
      disabled={!hydrated}
      onClick={onClick}
    >
      {children}
    </Button>
  );
}

const DECEASED_WARNING_KEY = 'deceased_name_warning';

function TerminologySection(props: SectionProps<'terminology'>) {
  const { initial } = props;
  const [deceasedWarning, setDeceasedWarning] = useState(
    () => initial?.[DECEASED_WARNING_KEY] ?? '',
  );
  const [rows, setRows] = useState(() => {
    const entries = Object.entries(initial ?? {}).filter(
      ([key]) => key !== DECEASED_WARNING_KEY,
    );
    if (entries.length === 0) return [{ id: 'saved-0', key: '', label: '' }];
    return entries.map(([key, label], index) => ({ id: `saved-${index}`, key, label }));
  });
  const saving = useSettingSave('terminology', props);
  const { setNotice } = saving;

  async function onSave() {
    const record: Record<string, string> = {};
    const warningText = deceasedWarning.trim();
    if (warningText) {
      record[DECEASED_WARNING_KEY] = warningText;
    }
    for (const row of rows) {
      const key = row.key.trim();
      const label = row.label.trim();
      if (!key && !label) continue;
      if (!key || !label) {
        setNotice({ tone: 'err', text: 'Each term needs a key and a label.' });
        return;
      }
      if (key === DECEASED_WARNING_KEY) {
        setNotice({
          tone: 'err',
          text: 'Use the deceased-name warning field above for cultural-safety copy.',
        });
        return;
      }
      if (record[key]) {
        setNotice({ tone: 'err', text: 'Term keys must be unique.' });
        return;
      }
      record[key] = label;
    }
    await saving.save(Object.keys(record).length > 0 ? record : null);
  }

  return (
    <Section
      id="terminology-heading"
      title="Terminology and cultural safety"
      description="Labels and cultural-safety guidance this organisation prefers. Keys are short identifiers such as applicant or council."
    >
      <div className="grid gap-2">
        <Label htmlFor="cultural-safety-deceased-warning">
          Deceased-name warning (optional)
        </Label>
        <Textarea
          id="cultural-safety-deceased-warning"
          value={deceasedWarning}
          onChange={(event) => setDeceasedWarning(event.target.value)}
          maxLength={500}
          rows={3}
          placeholder="Shown before revealing the name of a deceased relative on family links. Leave blank for the default warning."
        />
        <p className="text-muted-foreground text-xs">
          Up to 500 characters. Stored as organisation guidance and never copied into the
          audit trail.
        </p>
      </div>
      {rows.map((row, index) => (
        <div key={row.id} className="grid gap-3 sm:grid-cols-2">
          <div className="grid gap-2">
            <Label htmlFor={`term-key-${row.id}`}>Key</Label>
            <Input
              id={`term-key-${row.id}`}
              value={row.key}
              onChange={(event) =>
                setRows((current) =>
                  current.map((item) =>
                    item.id === row.id ? { ...item, key: event.target.value } : item,
                  ),
                )
              }
              placeholder={index === 0 ? 'applicant' : ''}
              autoCapitalize="none"
              spellCheck={false}
            />
          </div>
          <div className="grid gap-2">
            <Label htmlFor={`term-label-${row.id}`}>Label</Label>
            <Input
              id={`term-label-${row.id}`}
              value={row.label}
              onChange={(event) =>
                setRows((current) =>
                  current.map((item) =>
                    item.id === row.id ? { ...item, label: event.target.value } : item,
                  ),
                )
              }
            />
          </div>
        </div>
      ))}
      <div>
        <AddRowButton
          onClick={() =>
            setRows((current) => [...current, { id: newId(), key: '', label: '' }])
          }
        >
          Add term
        </AddRowButton>
      </div>
      <SaveBar
        saving={saving}
        saved={Object.entries(saving.saved ?? {}).map(([key, label]) =>
          key === DECEASED_WARNING_KEY
            ? `Deceased-name warning: ${label}`
            : `${key}: ${label}`,
        )}
        onSave={onSave}
      />
    </Section>
  );
}

function BrandingSection(props: SectionProps<'branding'>) {
  const { initial } = props;
  const [primaryColor, setPrimaryColor] = useState(initial?.primaryColor ?? '');
  const [logoRef, setLogoRef] = useState(initial?.logoRef ?? '');
  const saving = useSettingSave('branding', props);

  async function onSave() {
    const color = primaryColor.trim();
    const logo = logoRef.trim();
    const value =
      !color && !logo
        ? null
        : {
            ...(color ? { primaryColor: color } : {}),
            ...(logo ? { logoRef: logo } : {}),
          };
    await saving.save(value);
  }

  return (
    <Section
      id="branding-heading"
      title="Branding"
      description="The primary colour is used on certificates. Use a hex colour such as #1B4D3E."
    >
      <div className="grid gap-2">
        <Label htmlFor="brand-color">Primary colour</Label>
        <Input
          id="brand-color"
          value={primaryColor}
          onChange={(event) => setPrimaryColor(event.target.value)}
          placeholder="#1B4D3E"
          autoCapitalize="none"
          spellCheck={false}
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="brand-logo">Logo reference</Label>
        <Input
          id="brand-logo"
          value={logoRef}
          onChange={(event) => setLogoRef(event.target.value)}
          placeholder="Stored file reference, not a public URL"
        />
      </div>
      <SaveBar
        saving={saving}
        saved={[
          saving.saved?.primaryColor && `Primary colour: ${saving.saved.primaryColor}`,
          saving.saved?.logoRef && `Logo reference: ${saving.saved.logoRef}`,
        ]}
        onSave={onSave}
      />
    </Section>
  );
}

function GuidanceSection({
  field,
  title,
  description,
  ...props
}: SectionProps<'publicGuidance' | 'eligibilityGuidance'> & {
  field: 'publicGuidance' | 'eligibilityGuidance';
  title: string;
  description: string;
}) {
  const { initial } = props;
  const [heading, setHeading] = useState(initial?.title ?? '');
  const [body, setBody] = useState(initial?.body ?? '');
  const saving = useSettingSave(field, props);
  const { setNotice } = saving;

  async function onSave() {
    const titleText = heading.trim();
    const bodyText = body.trim();
    if (!bodyText && titleText) {
      setNotice({ tone: 'err', text: 'Add the guidance text.' });
      return;
    }
    const value = bodyText
      ? { body: bodyText, ...(titleText ? { title: titleText } : {}) }
      : null;
    await saving.save(value);
  }

  return (
    <Section id={`${field}-heading`} title={title} description={description}>
      <div className="grid gap-2">
        <Label htmlFor={`${field}-title`}>Title</Label>
        <Input
          id={`${field}-title`}
          value={heading}
          onChange={(event) => setHeading(event.target.value)}
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor={`${field}-body`}>Text</Label>
        <Textarea
          id={`${field}-body`}
          value={body}
          onChange={(event) => setBody(event.target.value)}
        />
      </div>
      <SaveBar
        saving={saving}
        saved={[saving.saved?.title, saving.saved?.body]}
        onSave={onSave}
      />
    </Section>
  );
}

function EvidenceSection(props: SectionProps<'evidenceRequirements'>) {
  const { initial } = props;
  const [intro, setIntro] = useState(initial?.intro ?? '');
  const [items, setItems] = useState(() =>
    (initial?.items ?? []).map((item, index) => ({
      id: `saved-${index}`,
      label: item.label,
      detail: item.detail ?? '',
      required: item.required === true,
    })),
  );
  const saving = useSettingSave('evidenceRequirements', props);
  const { setNotice } = saving;

  async function onSave() {
    const cleaned: Array<{ label: string; detail?: string; required?: boolean }> = [];
    for (const item of items) {
      const label = item.label.trim();
      const detail = item.detail.trim();
      if (!label && !detail && !item.required) continue;
      if (!label) {
        setNotice({ tone: 'err', text: 'Each evidence item needs a label.' });
        return;
      }
      cleaned.push({
        label,
        ...(detail ? { detail } : {}),
        ...(item.required ? { required: true } : {}),
      });
    }
    const introText = intro.trim();
    const value =
      cleaned.length === 0 && !introText
        ? null
        : { items: cleaned, ...(introText ? { intro: introText } : {}) };
    await saving.save(value);
  }

  return (
    <Section
      id="evidence-requirements-heading"
      title="Evidence requirements"
      description="Shown in the case workspace when staff request or upload evidence. This list does not decide an application."
    >
      <div className="grid gap-2">
        <Label htmlFor="evidence-intro">Introduction</Label>
        <Textarea
          id="evidence-intro"
          value={intro}
          onChange={(event) => setIntro(event.target.value)}
          rows={3}
        />
      </div>
      {items.map((item) => (
        <div key={item.id} className="grid gap-3">
          <div className="grid gap-2">
            <Label htmlFor={`evidence-label-${item.id}`}>Label</Label>
            <Input
              id={`evidence-label-${item.id}`}
              value={item.label}
              onChange={(event) =>
                setItems((current) =>
                  current.map((row) =>
                    row.id === item.id ? { ...row, label: event.target.value } : row,
                  ),
                )
              }
            />
          </div>
          <div className="grid gap-2">
            <Label htmlFor={`evidence-detail-${item.id}`}>Detail</Label>
            <Input
              id={`evidence-detail-${item.id}`}
              value={item.detail}
              onChange={(event) =>
                setItems((current) =>
                  current.map((row) =>
                    row.id === item.id ? { ...row, detail: event.target.value } : row,
                  ),
                )
              }
            />
          </div>
          <label
            className="flex items-center gap-2 text-sm"
            htmlFor={`evidence-asked-${item.id}`}
          >
            <input
              id={`evidence-asked-${item.id}`}
              type="checkbox"
              checked={item.required}
              onChange={(event) =>
                setItems((current) =>
                  current.map((row) =>
                    row.id === item.id ? { ...row, required: event.target.checked } : row,
                  ),
                )
              }
              className="border-input text-primary focus-visible:ring-ring size-5 rounded"
            />
            Asked for
          </label>
        </div>
      ))}
      <div>
        <AddRowButton
          onClick={() =>
            setItems((current) => [
              ...current,
              { id: newId(), label: '', detail: '', required: false },
            ])
          }
        >
          Add item
        </AddRowButton>
      </div>
      <SaveBar
        saving={saving}
        saved={[
          saving.saved?.intro,
          ...(saving.saved?.items ?? []).map(
            (item) =>
              `${item.label}${item.detail ? `: ${item.detail}` : ''}${item.required ? ' (asked for)' : ''}`,
          ),
        ]}
        onSave={onSave}
      />
    </Section>
  );
}

function ConsentSection(props: SectionProps<'consentWording'>) {
  const { initial } = props;
  const [title, setTitle] = useState(initial?.title ?? '');
  const [version, setVersion] = useState(initial?.version ?? '');
  const [body, setBody] = useState(initial?.body ?? '');
  const saving = useSettingSave('consentWording', props);
  const { setNotice } = saving;

  async function onSave() {
    const titleText = title.trim();
    const versionText = version.trim();
    const bodyText = body.trim();
    if (!bodyText && (titleText || versionText)) {
      setNotice({ tone: 'err', text: 'Add the consent wording.' });
      return;
    }
    const value = bodyText
      ? {
          body: bodyText,
          ...(titleText ? { title: titleText } : {}),
          ...(versionText ? { version: versionText } : {}),
        }
      : null;
    await saving.save(value);
  }

  return (
    <Section
      id="consent-heading"
      title="Consent wording"
      description="Shown on public form links before the recipient submits. Saving this text does not record a person's consent."
    >
      <div className="grid gap-2">
        <Label htmlFor="consent-title">Title</Label>
        <Input
          id="consent-title"
          value={title}
          onChange={(event) => setTitle(event.target.value)}
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="consent-version">Version</Label>
        <Input
          id="consent-version"
          value={version}
          onChange={(event) => setVersion(event.target.value)}
          placeholder="2026-10"
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="consent-body">Wording</Label>
        <Textarea
          id="consent-body"
          value={body}
          onChange={(event) => setBody(event.target.value)}
        />
      </div>
      <SaveBar
        saving={saving}
        saved={[
          saving.saved?.title,
          saving.saved?.version && `Version ${saving.saved.version}`,
          saving.saved?.body,
        ]}
        onSave={onSave}
      />
    </Section>
  );
}

function RetentionSection(props: SectionProps<'retentionDefaults'>) {
  const { initial } = props;
  const [applicationDays, setApplicationDays] = useState(
    initial?.applicationDays?.toString() ?? '',
  );
  const [evidenceDays, setEvidenceDays] = useState(
    initial?.evidenceDays?.toString() ?? '',
  );
  const [decisionDays, setDecisionDays] = useState(
    initial?.decisionDays?.toString() ?? '',
  );
  const [certificateDays, setCertificateDays] = useState(
    initial?.certificateDays?.toString() ?? '',
  );
  const saving = useSettingSave('retentionDefaults', props);
  const { setNotice } = saving;

  function days(raw: string): number | undefined | null {
    const trimmed = raw.trim();
    if (!trimmed) return undefined;
    if (!/^\d+$/.test(trimmed)) return null;
    return Number(trimmed);
  }

  async function onSave() {
    const parsed = {
      applicationDays: days(applicationDays),
      evidenceDays: days(evidenceDays),
      decisionDays: days(decisionDays),
      certificateDays: days(certificateDays),
    };
    if (Object.values(parsed).some((value) => value === null)) {
      setNotice({
        tone: 'err',
        text: 'Retention periods must be whole numbers of days.',
      });
      return;
    }
    const value = {
      ...(parsed.applicationDays !== undefined
        ? { applicationDays: parsed.applicationDays }
        : {}),
      ...(parsed.evidenceDays !== undefined ? { evidenceDays: parsed.evidenceDays } : {}),
      ...(parsed.decisionDays !== undefined ? { decisionDays: parsed.decisionDays } : {}),
      ...(parsed.certificateDays !== undefined
        ? { certificateDays: parsed.certificateDays }
        : {}),
    };
    await saving.save(Object.keys(value).length > 0 ? value : null);
  }

  const fields = [
    ['retention-application', 'Application days', applicationDays, setApplicationDays],
    ['retention-evidence', 'Evidence days', evidenceDays, setEvidenceDays],
    ['retention-decision', 'Decision days', decisionDays, setDecisionDays],
    ['retention-certificate', 'Certificate days', certificateDays, setCertificateDays],
  ] as const;

  return (
    <Section
      id="retention-heading"
      title="Retention defaults"
      description="Numbers this organisation wants on record. They do not themselves delete or keep any record."
    >
      <div className="grid gap-3 sm:grid-cols-2">
        {fields.map(([id, label, value, setValue]) => (
          <div key={id} className="grid gap-2">
            <Label htmlFor={id}>{label}</Label>
            <Input
              id={id}
              inputMode="numeric"
              value={value}
              onChange={(event) => setValue(event.target.value)}
            />
          </div>
        ))}
      </div>
      <SaveBar
        saving={saving}
        saved={[
          saving.saved?.applicationDays &&
            `Application days: ${saving.saved.applicationDays}`,
          saving.saved?.evidenceDays && `Evidence days: ${saving.saved.evidenceDays}`,
          saving.saved?.decisionDays && `Decision days: ${saving.saved.decisionDays}`,
          saving.saved?.certificateDays &&
            `Certificate days: ${saving.saved.certificateDays}`,
        ].map((line) => line || undefined)}
        onSave={onSave}
      />
    </Section>
  );
}

function ContactsSection(props: SectionProps<'escalationContacts'>) {
  const { initial } = props;
  const [contacts, setContacts] = useState(() =>
    (initial?.contacts ?? []).map((contact, index) => ({
      id: `saved-${index}`,
      role: contact.role,
      name: contact.name ?? '',
      email: contact.email ?? '',
      phone: contact.phone ?? '',
    })),
  );
  const saving = useSettingSave('escalationContacts', props);
  const { setNotice } = saving;

  async function onSave() {
    const cleaned: Array<{
      role: string;
      name?: string;
      email?: string;
      phone?: string;
    }> = [];
    for (const contact of contacts) {
      const role = contact.role.trim();
      const name = contact.name.trim();
      const email = contact.email.trim();
      const phone = contact.phone.trim();
      if (!role && !name && !email && !phone) continue;
      if (!role || (!name && !email && !phone)) {
        setNotice({
          tone: 'err',
          text: 'Each contact needs a role and a name, email or phone.',
        });
        return;
      }
      cleaned.push({
        role,
        ...(name ? { name } : {}),
        ...(email ? { email } : {}),
        ...(phone ? { phone } : {}),
      });
    }
    await saving.save(cleaned.length > 0 ? { contacts: cleaned } : null);
  }

  return (
    <Section
      id="contacts-heading"
      title="Escalation contacts"
      description="Safeguarding contacts for staff. Names, emails and phones are stored here and are left out of the audit trail."
    >
      {contacts.map((contact) => (
        <div key={contact.id} className="grid gap-3 sm:grid-cols-2">
          {(
            [
              ['role', 'Role', contact.role],
              ['name', 'Name', contact.name],
              ['email', 'Email', contact.email],
              ['phone', 'Phone', contact.phone],
            ] as const
          ).map(([key, label, value]) => (
            <div key={key} className="grid gap-2">
              <Label htmlFor={`contact-${key}-${contact.id}`}>{label}</Label>
              <Input
                id={`contact-${key}-${contact.id}`}
                type={key === 'email' ? 'email' : 'text'}
                value={value}
                onChange={(event) =>
                  setContacts((current) =>
                    current.map((row) =>
                      row.id === contact.id ? { ...row, [key]: event.target.value } : row,
                    ),
                  )
                }
              />
            </div>
          ))}
        </div>
      ))}
      <div>
        <AddRowButton
          onClick={() =>
            setContacts((current) => [
              ...current,
              { id: newId(), role: '', name: '', email: '', phone: '' },
            ])
          }
        >
          Add contact
        </AddRowButton>
      </div>
      <SaveBar
        saving={saving}
        saved={(saving.saved?.contacts ?? []).map((contact) =>
          [contact.role, contact.name, contact.email, contact.phone]
            .filter(Boolean)
            .join(', '),
        )}
        onSave={onSave}
      />
    </Section>
  );
}

function ChecklistSection({ initial }: { initial: ReadinessChecklistView | null }) {
  const hydrated = useHydrated();
  const [items, setItems] = useState(initial?.items ?? []);
  const [pending, setPending] = useState<string | null>(null);
  const [notice, setNotice] = useState<Notice>(null);

  async function record(item: string, complete: boolean) {
    setPending(item);
    setNotice(null);
    try {
      const response = await fetch('/api/organisation/readiness', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ item, complete }),
      });
      if (!response.ok) {
        setNotice({
          tone: 'err',
          text:
            response.status === 403
              ? 'No permission for that action.'
              : 'Could not record that item. Try again.',
        });
        return;
      }
      const body = (await response.json()) as { checklist: ReadinessChecklistView };
      setItems(body.checklist.items);
      setNotice({ tone: 'ok', text: 'Recorded.' });
    } catch {
      setNotice({ tone: 'err', text: 'Could not record that item. Try again.' });
    } finally {
      setPending(null);
    }
  }

  return (
    <Section
      id="readiness-heading"
      title="Readiness checklist"
      description="A person records each onboarding item. Nothing here is ticked automatically, and nothing here decides an application."
    >
      {initial === null ? (
        <p className="text-muted-foreground text-sm">
          The stored checklist could not be read. Ask the platform operator to record it
          again.
        </p>
      ) : (
        <ul className="flex flex-col gap-3">
          {items.map((item) => (
            <li key={item.key}>
              <label
                className="flex items-start gap-2 text-sm"
                htmlFor={`ready-${item.key}`}
              >
                <input
                  id={`ready-${item.key}`}
                  type="checkbox"
                  checked={item.complete}
                  disabled={!hydrated || pending !== null}
                  onChange={(event) => record(item.key, event.target.checked)}
                  className="border-input text-primary focus-visible:ring-ring mt-0.5 size-5 rounded"
                />
                {item.label}
              </label>
            </li>
          ))}
        </ul>
      )}
      <NoticeLine notice={notice} />
    </Section>
  );
}

/** Admin editor for organisation settings and domain verification. */
export function OrganisationSettingsEditor({
  organisationId,
  initialSettings,
  initialDomains,
  initialChecklist,
}: {
  /** Saves are refused if the person has since switched organisation. */
  organisationId: string;
  initialSettings: OrganisationSettingsView;
  initialDomains: OrganisationDomainView[];
  /** From onboarding readiness; null when the stored checklist is unreadable. */
  initialChecklist: ReadinessChecklistView | null;
}) {
  const [settings, setSettings] = useState(initialSettings);
  /** How many times each section has been started again from the saved copy. */
  const [restarts, setRestarts] = useState<Partial<Record<SettingsField, number>>>({});
  function section<F extends SettingsField>(field: F): SectionProps<F> {
    return {
      organisationId,
      initial: settings[field],
      onDiscard: (saved) => {
        setSettings((current) => ({ ...current, [field]: saved }));
        setRestarts((current) => ({ ...current, [field]: (current[field] ?? 0) + 1 }));
      },
    };
  }
  const restart = (field: SettingsField) => `${field}-${restarts[field] ?? 0}`;

  return (
    <div className="flex flex-col gap-8">
      <header>
        <h1 className="text-2xl font-semibold tracking-tight">Organisation settings</h1>
        <p className="text-muted-foreground mt-2 text-sm">
          Wording, branding and domains for this organisation. Each save is audited
          without personal contact details or the full text of guidance.
        </p>
      </header>
      <Alert tone="info" title="Guidance only">
        These settings never score, rank, predict, approve or reject Aboriginality.
        Outcomes stay human decisions.
      </Alert>
      <TerminologySection key={restart('terminology')} {...section('terminology')} />
      <BrandingSection key={restart('branding')} {...section('branding')} />
      <GuidanceSection
        field="publicGuidance"
        title="Public guidance"
        description="Staff reference for how the organisation explains the process. It is not published on the public form."
        key={restart('publicGuidance')}
        {...section('publicGuidance')}
      />
      <GuidanceSection
        field="eligibilityGuidance"
        title="Eligibility guidance"
        description="Informational wording for staff. It is not applied as a rule and never determines Aboriginality."
        key={restart('eligibilityGuidance')}
        {...section('eligibilityGuidance')}
      />
      <EvidenceSection
        key={restart('evidenceRequirements')}
        {...section('evidenceRequirements')}
      />
      <ConsentSection key={restart('consentWording')} {...section('consentWording')} />
      <RetentionSection
        key={restart('retentionDefaults')}
        {...section('retentionDefaults')}
      />
      <ContactsSection
        key={restart('escalationContacts')}
        {...section('escalationContacts')}
      />
      <ChecklistSection initial={initialChecklist} />
      <OrganisationDomainsPanel initialDomains={initialDomains} />
    </div>
  );
}
