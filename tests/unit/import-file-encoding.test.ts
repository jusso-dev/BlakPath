import { describe, expect, it } from 'vitest';
import { createApplicationSchema } from '@/domains/applications/schemas';
import { parseApplicationImportLines } from '@/domains/imports/parse-lines';
import { decodeImportFile } from '@/domains/imports/read-file';

const CSV = 'Name,Priority\nYolŋu Marika,high\nJosé Núñez,normal\n';

describe('decodeImportFile', () => {
  it('reads UTF-8, with or without a byte order mark', () => {
    expect(decodeImportFile(Buffer.from(CSV))).toBe(CSV);
    expect(decodeImportFile(Buffer.from(`\uFEFF${CSV}`))).toBe(CSV);
  });

  it('reads the UTF-16 that Excel saves as Unicode Text', () => {
    const little = Buffer.from(`\uFEFF${CSV}`, 'utf16le');
    expect(decodeImportFile(little)).toBe(CSV);
    expect(decodeImportFile(Buffer.from(little).swap16())).toBe(CSV);
  });

  it('refuses the older format Excel uses for plain CSV', () => {
    expect(decodeImportFile(Buffer.from('Name\nJosé Núñez\n', 'latin1'))).toBeNull();
  });
});

describe('names damaged before import', () => {
  it.each(['Jos\uFFFD Jones', 'Yol?u Marika', '?gurru Marika'])(
    'asks the person to check %s',
    (name) => {
      const { rows, errors } = parseApplicationImportLines(`Ada Jones\n${name}, high`);
      expect(rows.map((row) => row.applicantName)).toEqual(['Ada Jones']);
      expect(errors).toEqual([
        { line: 2, message: expect.stringContaining(name) as string },
      ]);
    },
  );

  it.each(['Yolŋu Marika', 'Ḏäkuy Yunupiŋu', "Galiwin'ku O’Brien", 'Name unknown (?)'])(
    'accepts %s',
    (name) => {
      expect(parseApplicationImportLines(name)).toEqual({
        rows: [{ applicantName: name }],
        errors: [],
      });
    },
  );

  it('is refused by the server too', () => {
    expect(
      createApplicationSchema.safeParse({ applicantName: 'Jos\uFFFD Jones' }).success,
    ).toBe(false);
    expect(
      createApplicationSchema.safeParse({ applicantName: 'Yolŋu Marika' }).success,
    ).toBe(true);
  });
});

describe('rows pasted from a spreadsheet', () => {
  it('reads tab-separated columns, and leaves commas inside names alone', () => {
    const pasted = [
      '# from the old register',
      'Reference\tFull name\tPriority',
      'REF-1\tMarika, Ada\tHigh',
      'REF-2\t"Jones ""Jono"" Smith"\t',
    ].join('\r\n');
    expect(parseApplicationImportLines(pasted)).toEqual({
      rows: [
        { applicantName: 'Marika, Ada', priority: 'high', externalReference: 'REF-1' },
        { applicantName: 'Jones "Jono" Smith', externalReference: 'REF-2' },
      ],
      errors: [],
    });
  });

  it('still reads a comma file whose quoted name holds a tab', () => {
    expect(parseApplicationImportLines('"Ada\tJones",high').rows).toEqual([
      { applicantName: 'Ada\tJones', priority: 'high' },
    ]);
  });
});
