export { deriveAttention, type AttentionItem, type PipelineCounts } from './attention';

/** A display-safe weekly count used by the dashboard's application activity chart. */
export interface ApplicationActivityPoint {
  label: string;
  count: number;
}
