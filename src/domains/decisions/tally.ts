/**
 * Decision status & vote tally — pure and testable.
 *
 * The tally counts votes mechanically. It NEVER decides the application: the
 * outcome is recorded by an authorised human (the chair) on finalisation. The
 * `indicativeResult` helper is advisory only — a convenience for the UI, not an
 * input to any automatic determination.
 */

export const DECISION_STATUSES = ['proposed', 'finalised', 'withdrawn'] as const;
export type DecisionStatus = (typeof DECISION_STATUSES)[number];

export const DECISION_OUTCOMES = ['confirmed', 'not_confirmed', 'deferred'] as const;
export type DecisionOutcome = (typeof DECISION_OUTCOMES)[number];

export const VOTE_CHOICES = ['for', 'against', 'abstain'] as const;
export type VoteChoice = (typeof VOTE_CHOICES)[number];

/**
 * Case stages in which an authorised human may propose a decision.
 * Earlier stages (including `in_review`) are not committee business.
 */
export const PROPOSABLE_CASE_STATUSES = ['ready_for_committee', 'in_committee'] as const;

/** May a decision be proposed while the case is in `status`? Pure. */
export function canProposeOnCase(status: string): boolean {
  return (PROPOSABLE_CASE_STATUSES as readonly string[]).includes(status);
}

/** Voting, finalising and withdrawing are only possible while `proposed`. */
export function canVote(status: DecisionStatus): boolean {
  return status === 'proposed';
}
export function canFinalise(status: DecisionStatus): boolean {
  return status === 'proposed';
}
export function canWithdraw(status: DecisionStatus): boolean {
  return status === 'proposed';
}

export interface VoteTally {
  for: number;
  against: number;
  abstain: number;
  /** Votes counted above. */
  total: number;
  /** Votes kept on record but left out, because the voter has a conflict. */
  notCounted: number;
}

/** Count votes by choice, leaving out those of anyone in `conflicted`. Pure. */
export function tallyVotes(
  votes: ReadonlyArray<{ choice: VoteChoice; voterUserId?: string }>,
  conflicted: ReadonlySet<string> = new Set(),
): VoteTally {
  const tally: VoteTally = { for: 0, against: 0, abstain: 0, total: 0, notCounted: 0 };
  for (const vote of votes) {
    if (vote.voterUserId !== undefined && conflicted.has(vote.voterUserId)) {
      tally.notCounted += 1;
      continue;
    }
    tally[vote.choice] += 1;
    tally.total += 1;
  }
  return tally;
}

/**
 * Does a conflict keep the voter's vote out of the count? While the decision is
 * open (`finalisedAt` null), any conflict not cleared does. Once finalised, only
 * one that was in force at that moment. Pure.
 */
export function conflictApplies(
  conflict: { status: string; createdAt: Date; clearedAt: Date | null },
  finalisedAt: Date | null,
): boolean {
  const cleared = conflict.status === 'cleared';
  if (!finalisedAt) return !cleared;
  if (conflict.createdAt > finalisedAt) return false;
  return !cleared || (conflict.clearedAt ?? finalisedAt) > finalisedAt;
}

/**
 * Advisory tendency of the vote — 'for', 'against' or 'tie'. Abstentions do not
 * count either way. This is DISPLAY ONLY; it does not finalise anything and the
 * chair records the real outcome as a human act.
 */
export function indicativeResult(tally: VoteTally): 'for' | 'against' | 'tie' {
  if (tally.for > tally.against) return 'for';
  if (tally.against > tally.for) return 'against';
  return 'tie';
}
