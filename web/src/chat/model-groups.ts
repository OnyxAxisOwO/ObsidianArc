// Group chips for the model picker. The server tags each listed model with
// the user groups it belongs to. Chips are only offered when they can narrow
// the list, so an instance with one group looks exactly as it did before.

import { matchesSearch } from '@/lib/search';
import type { AvailableModel } from './useModels';

/**
 * The group chips worth showing: each group named on the listed models, or
 * none when fewer than two exist or every model carries the same set (no chip
 * would narrow the list then).
 */
export function groupFilterOptions(list: AvailableModel[]): string[] {
  const groups: string[] = [];
  for (const model of list) {
    for (const name of model.group_names ?? []) {
      if (!groups.includes(name)) groups.push(name);
    }
  }
  if (groups.length < 2) return [];
  const shape = (model: AvailableModel) => [...(model.group_names ?? [])].sort().join('\0');
  const first = shape(list[0]!);
  if (list.every((model) => shape(model) === first)) return [];
  return groups;
}

/** The listed models matching the active group chip and the search text. */
export function filterModels(list: AvailableModel[], query: string, group: string): AvailableModel[] {
  return list.filter(
    (entry) =>
      (!group || (entry.group_names ?? []).includes(group)) &&
      matchesSearch(
        query,
        entry.display_name,
        entry.description ?? '',
        entry.api_name ?? '',
        ...(entry.group_names ?? []),
      ),
  );
}
