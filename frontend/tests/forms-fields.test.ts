import { describe, expect, it } from 'vitest';
import { z } from 'zod';
import { makeEmptyField, slugifyKey, uniqueKey } from '@/lib/forms/builder-helpers';
import {
  buildResponseSchema,
  FormFieldsArraySchema,
  formatAnswerValue,
  validateDraft,
  validateResponse,
  type FormField,
} from '@/lib/forms/fields';

describe('forms/fields (Zod v4 jitless CSP safety)', () => {
  it('configures Zod v4 jitless mode in browser environments and never invokes eval/Function', () => {
    expect(z.config().jitless).toBe(true);

    const originalFunction = globalThis.Function;
    let dynamicEvalCalled = false;
    const FunctionProxy = new Proxy(originalFunction, {
      construct() {
        dynamicEvalCalled = true;
        throw new Error('CSP violation: new Function() must not be called');
      },
      apply() {
        dynamicEvalCalled = true;
        throw new Error('CSP violation: Function() must not be called');
      },
    });
    globalThis.Function = FunctionProxy;

    try {
      const fields: FormField[] = [
        {
          id: '11111111-1111-4111-8111-111111111111',
          key: 'full_name',
          label: 'Full name',
          type: 'text',
          required: true,
        },
        {
          id: '22222222-2222-4222-8222-222222222222',
          key: 'contact_email',
          label: 'Email',
          type: 'email',
          required: false,
        },
        {
          id: '33333333-3333-4333-8333-333333333333',
          key: 'country_connection',
          label: 'Region',
          type: 'select',
          required: true,
          options: ['North', 'South'],
        },
      ];

      expect(FormFieldsArraySchema.safeParse(fields).success).toBe(true);
      const schema = buildResponseSchema(fields);
      expect(
        schema.safeParse({
          full_name: 'Kylie',
          contact_email: 'kylie@example.org',
          country_connection: 'North',
        }).success,
      ).toBe(true);

      const validated = validateResponse(fields, {
        full_name: 'Kylie',
        country_connection: 'North',
        extra_ignored: 'nope',
      });
      expect(validated.success).toBe(true);
      if (validated.success) {
        expect(validated.data).not.toHaveProperty('extra_ignored');
      }

      const draft = validateDraft(fields, { full_name: 'Kylie' });
      expect(draft).toEqual({ success: true, data: { full_name: 'Kylie' } });
      expect(dynamicEvalCalled).toBe(false);
    } finally {
      globalThis.Function = originalFunction;
    }
  });

  it('formats answers and generates unique field keys', () => {
    expect(formatAnswerValue(true)).toBe('Yes');
    expect(formatAnswerValue(false)).toBe('No');
    expect(formatAnswerValue(['A', 'B'])).toBe('A, B');
    expect(formatAnswerValue('file-id', 'file')).toBe('File uploaded');
    expect(formatAnswerValue(null)).toBe('—');

    expect(slugifyKey('123 Full Name!')).toBe('full_name');
    const taken = new Set(['short_text']);
    expect(uniqueKey('short_text', taken)).toBe('short_text_2');
    const field = makeEmptyField('select', taken);
    expect(field.type).toBe('select');
    if (field.type === 'select') {
      expect(field.options).toEqual(['Option 1']);
    }
  });
});
