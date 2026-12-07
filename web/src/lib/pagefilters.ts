import { useCallback, useState } from "react";
import type { PageFilters } from "./viewstate";

/** What the App hands a page that keeps its filters in the URL (`PAGE_FILTER_KEYS`). */
export interface PageFilterProps {
  filters?: PageFilters;
  /** Sets the keys of the patch; null takes one out. */
  onFilters?(patch: Record<string, string | null>): void;
}

/**
 * One page filter: its value, and the setter. Under the App it is the URL's
 * (`filters`, `onFilters`), so a filtered page survives opening a concept and
 * coming back, Back, and a link; rendered alone (a test, an embed) it is the
 * component's own state. The value is a string, null when absent.
 */
export function usePageFilter(
  key: string,
  { filters, onFilters }: PageFilterProps,
): [string | null, (value: string | null) => void] {
  const [local, setLocal] = useState<string | null>(null);
  const controlled = onFilters !== undefined;
  const set = useCallback(
    (value: string | null) => (onFilters ? onFilters({ [key]: value }) : setLocal(value)),
    [key, onFilters],
  );
  return [controlled ? (filters?.[key] ?? null) : local, set];
}
