import { describe, expect, it } from 'vitest';
import { deriveAttention, type PipelineCounts } from '@/domains/dashboard/attention';
import { listApplicationsSchema } from '@/domains/applications/schemas';
import { pageFiltersSchema } from '@/domains/rights-requests/schemas';

/**
 * `deriveAttention` is pure display logic: it turns a pipeline snapshot into an
 * ordered list of prompts. It never determines anything about a person — it only
 * organises the workers' queue.
 */

/** A zeroed snapshot; individual tests raise the counts they care about. */
function emptyCounts(overrides: Partial<PipelineCounts> = {}): PipelineCounts {
  return {
    applicationsByStatus: {},
    applicationsNobodyAssigned: 0,
    evidencePendingScan: 0,
    evidenceInfected: 0,
    decisionsPending: 0,
    familyLinksPending: 0,
    reviewsInDraft: 0,
    meetingsUpcoming: 0,
    tasksByColumn: {},
    tasksOverdue: 0,
    rightsRequestsOverdue: 0,
    rightsRequestsDueSoon: 0,
    ...overrides,
  };
}

describe('deriveAttention', () => {
  it('returns an empty list when nothing needs attention', () => {
    expect(deriveAttention(emptyCounts())).toEqual([]);
  });

  it('only includes items with a positive count', () => {
    const items = deriveAttention(
      emptyCounts({ decisionsPending: 2, familyLinksPending: 0 }),
    );
    expect(items).toHaveLength(1);
    expect(items[0]?.key).toBe('decisions-pending');
    expect(items[0]?.count).toBe(2);
    // A zero-count field never appears.
    expect(items.some((i) => i.key === 'family-links-pending')).toBe(false);
  });

  it('links cases nobody is looking after to a filter the register accepts', () => {
    const [item] = deriveAttention(emptyCounts({ applicationsNobodyAssigned: 3 }));
    expect(item).toMatchObject({ severity: 'warning', count: 3 });
    const query = new URL(item?.href ?? '', 'https://example.test').searchParams;
    const assigneeUserId = query.get('assignee');
    expect(listApplicationsSchema.parse({ assigneeUserId }).assigneeUserId).toBe('none');
    expect(listApplicationsSchema.safeParse({ assigneeUserId: 'x' }).success).toBe(false);
  });

  it('surfaces infected evidence as critical and sorts it first', () => {
    const items = deriveAttention(
      emptyCounts({
        evidenceInfected: 1,
        evidencePendingScan: 9,
        decisionsPending: 5,
      }),
    );
    expect(items[0]?.key).toBe('evidence-infected');
    expect(items[0]?.severity).toBe('critical');
  });

  it('orders critical → warning → info regardless of count size', () => {
    const items = deriveAttention(
      emptyCounts({
        evidenceInfected: 1, // critical
        decisionsPending: 3, // warning
        evidencePendingScan: 100, // info, but a huge count
      }),
    );
    expect(items.map((i) => i.severity)).toEqual(['critical', 'warning', 'info']);
  });

  it('within a severity, sorts by count descending', () => {
    const items = deriveAttention(
      emptyCounts({
        applicationsByStatus: { awaiting_evidence: 2 }, // warning, count 2
        decisionsPending: 7, // warning, count 7
        tasksOverdue: 4, // warning, count 4
      }),
    );
    expect(items.map((i) => i.key)).toEqual([
      'decisions-pending',
      'tasks-overdue',
      'applications-awaiting-evidence',
    ]);
    expect(items.map((i) => i.count)).toEqual([7, 4, 2]);
  });

  it('puts overdue rights requests before ones that are only due soon', () => {
    const items = deriveAttention(
      emptyCounts({
        rightsRequestsOverdue: 1,
        rightsRequestsDueSoon: 6,
        tasksOverdue: 9,
      }),
    );
    expect(items.map((item) => [item.key, item.severity])).toEqual([
      ['rights-requests-overdue', 'critical'],
      ['tasks-overdue', 'warning'],
      ['rights-requests-due-soon', 'warning'],
    ]);
  });

  it('links rights requests to the register filter that lists them', () => {
    const items = deriveAttention(
      emptyCounts({ rightsRequestsOverdue: 1, rightsRequestsDueSoon: 1 }),
    );
    for (const item of items) {
      const query = new URL(item.href ?? '', 'https://example.test').searchParams;
      const filters = pageFiltersSchema.parse(Object.fromEntries(query));
      expect(filters.due, item.key).toBe(
        item.key === 'rights-requests-overdue' ? 'overdue' : 'due_soon',
      );
    }
    expect(items).toHaveLength(2);
  });

  it('reads applications awaiting evidence from the status record', () => {
    const items = deriveAttention(
      emptyCounts({ applicationsByStatus: { awaiting_evidence: 3, draft: 10 } }),
    );
    expect(items).toHaveLength(1);
    expect(items[0]?.key).toBe('applications-awaiting-evidence');
    expect(items[0]?.count).toBe(3);
  });
});
