export type OperationFile = { path: string; updated_at: string; size: number; affected?: string[] };

export function relatedOperationalKnowledge(files: OperationFile[], targets: Array<string | undefined>): OperationFile[] {
  const normalized = new Set(targets.filter((target): target is string => !!target).map((target) => target.trim().toLowerCase()).filter(Boolean));
  if (normalized.size === 0) return [];
  return files.filter((file) => file.affected?.some((target) => normalized.has(target.trim().toLowerCase())));
}

export function relatedActiveIssues(files: OperationFile[], targets: Array<string | undefined>): OperationFile[] {
  return relatedOperationalKnowledge(files, targets).filter((file) => file.path.startsWith('active/'));
}
