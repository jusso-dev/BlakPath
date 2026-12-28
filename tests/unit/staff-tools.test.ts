import { describe, expect, it } from 'vitest';
import { CONSENT_READ_PERMISSIONS } from '@/domains/consent/permissions';
import { parseApplicationImportLines } from '@/domains/imports/parse-lines';
import { REPRESENTATIVE_LIST_PERMISSIONS } from '@/domains/representatives/permissions';
import {
  staffHome,
  staffMenu,
  STAFF_TOOL_LINKS,
  visibleStaffTools,
} from '@/lib/navigation/staff-tools';
import { permissionsForRole } from '@/lib/permissions/roles';

function labelsFor(slug: Parameters<typeof permissionsForRole>[0]): string[] {
  return visibleStaffTools(new Set(permissionsForRole(slug))).map((link) => link.label);
}

describe('staff tool navigation', () => {
  it('hides tools a role cannot use', () => {
    const admin = labelsFor('organisation-admin');
    expect(admin).toEqual(
      expect.arrayContaining(['Reports', 'API keys', 'Webhooks', 'Single sign-on']),
    );
    expect(admin).toContain('Audit trail');
    expect(admin).toContain('Break-glass');
    expect(labelsFor('case-officer')).not.toContain('Break-glass');
    expect(admin).not.toContain('Retention');
    expect(admin).not.toContain('Imports');
    expect(admin).not.toContain('Consents');
    expect(admin).not.toContain('Representatives');

    const records = labelsFor('records-officer');
    expect(records).toEqual(expect.arrayContaining(['Reports', 'Retention']));
    expect(records).not.toContain('API keys');
    expect(records).not.toContain('Audit trail');

    const intake = labelsFor('intake-officer');
    expect(intake).toEqual(
      expect.arrayContaining(['Imports', 'Consents', 'Representatives']),
    );
    expect(intake).not.toContain('Webhooks');

    expect(labelsFor('applicant')).not.toContain('Representatives');
    expect(labelsFor('platform-operator')).toEqual([]);
    expect(visibleStaffTools(new Set())).toEqual([]);
  });

  it('starts each role on a page they can open', () => {
    const home = (slug: Parameters<typeof permissionsForRole>[0]) =>
      staffHome(new Set(permissionsForRole(slug)));
    expect(home('organisation-admin')).toBe('/dashboard');
    expect(home('committee-member')).toBe('/dashboard');
    for (const slug of [
      'case-officer',
      'genealogy-officer',
      'elder-cultural-authority',
    ] as const) {
      expect(home(slug)).toBe('/applications');
    }
    // Nothing but their own account.
    expect(staffHome(new Set())).toBe('/settings/security');
    const elder = staffMenu(new Set(permissionsForRole('elder-cultural-authority')));
    expect(elder.primary.map(({ label }) => label)).toEqual([
      'Applications',
      'Board',
      'Meetings',
      'Settings',
    ]);
  });

  it('uses the same permission lists as the services', () => {
    const consents = STAFF_TOOL_LINKS.find((link) => link.href === '/consents');
    const representatives = STAFF_TOOL_LINKS.find(
      (link) => link.href === '/representatives',
    );
    expect(consents?.anyOf).toEqual(CONSENT_READ_PERMISSIONS);
    expect(representatives?.anyOf).toEqual(REPRESENTATIVE_LIST_PERMISSIONS);
  });
});

describe('parseApplicationImportLines', () => {
  it('reads names, priorities, headers and comments', () => {
    const parsed = parseApplicationImportLines(
      ['# note', 'Name, Priority', 'Ada Smith, high', 'Bo Lee', ''].join('\n'),
    );
    expect(parsed.errors).toEqual([]);
    expect(parsed.rows).toEqual([
      { applicantName: 'Ada Smith', priority: 'high' },
      { applicantName: 'Bo Lee' },
    ]);
  });

  it('rejects a bad priority and a batch over 100', () => {
    const bad = parseApplicationImportLines('Ada, urgent');
    expect(bad.errors[0]?.message).toMatch(/low, normal or high/);

    const tooMany = parseApplicationImportLines(
      Array.from({ length: 101 }, (_, index) => `Person ${index}`).join('\n'),
    );
    expect(tooMany.errors.some((error) => error.message.includes('100'))).toBe(true);
  });

  it('parses RFC 4180 quoted CSV names, UTF-8 BOM, reordered headers, and external references', () => {
    const csv = [
      '\uFEFFExternal Reference, Name, Priority',
      'LEGACY-001, "Marika, Djalu", high',
      'LEGACY-002, "Auntie ""Nanna"" Rose", normal',
      "LEGACY-003, Galiwin'ku Applicant,",
    ].join('\r\n');
    const parsed = parseApplicationImportLines(csv, { maxRows: 5_000 });
    expect(parsed.errors).toEqual([]);
    expect(parsed.rows).toEqual([
      {
        applicantName: 'Marika, Djalu',
        priority: 'high',
        externalReference: 'LEGACY-001',
      },
      {
        applicantName: 'Auntie "Nanna" Rose',
        priority: 'normal',
        externalReference: 'LEGACY-002',
      },
      { applicantName: "Galiwin'ku Applicant", externalReference: 'LEGACY-003' },
    ]);

    const unclosed = parseApplicationImportLines('"Marika, Djalu, high');
    expect(unclosed.errors[0]?.message).toMatch(/closing quote/);
  });

  it('supports RFC 4180 quoted line breaks, comments with quotes, and rejects control chars in externalReference', () => {
    const csv = [
      '# O\'Brien\'s "draft" comment line',
      '"Ada\r\nJones",normal,LEGACY-001',
      'Bea Smith,normal,LEGACY\t002',
      'Cara Lee,urgent,LEGACY-003',
    ].join('\r\n');

    const parsed = parseApplicationImportLines(csv);
    expect(parsed.rows).toEqual([
      {
        applicantName: 'Ada\nJones',
        priority: 'normal',
        externalReference: 'LEGACY-001',
      },
    ]);
    expect(parsed.errors).toEqual([
      {
        line: 4,
        message: 'External reference cannot contain control characters.',
      },
      {
        line: 5,
        message: 'Priority must be low, normal or high.',
      },
    ]);
  });
});
