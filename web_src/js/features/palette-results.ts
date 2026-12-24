import {GET} from '../modules/fetch.ts';
import type {PaletteResult} from './command-palette.ts';

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

export async function readJSON(url: string, signal: AbortSignal): Promise<unknown> {
  const response = await GET(url, {signal});
  if (!response.ok) throw new Error(`Search failed: ${response.status}`);
  return response.json();
}

export function readRepositories(data: unknown): PaletteResult[] {
  if (!isRecord(data) || !Array.isArray(data.data)) throw new Error('Invalid repositories');
  // the web search wraps each repository, the API search does not
  const repos = data.data.filter(isRecord).map((item) => isRecord(item.repository) ? item.repository : item);
  repos.sort((a, b) => Number(a.fork === true) - Number(b.fork === true)); // a fork has the same name as what it was forked from
  return repos.flatMap((repo): PaletteResult[] => {
    if (typeof repo.full_name !== 'string') return [];
    const description = typeof repo.description === 'string' ? repo.description : '';
    return [{section: 'repositories', label: repo.full_name, detail: description || undefined, url: `${window.config.appSubUrl}/${repo.full_name}`}];
  });
}

export function readIssues(data: unknown, repoLink: string): PaletteResult[] {
  if (!Array.isArray(data)) throw new Error('Invalid issues');
  return data.filter(isRecord).flatMap((item): PaletteResult[] => {
    if (typeof item.number !== 'number' || typeof item.title !== 'string') return [];
    return [{section: 'issues', label: `#${item.number} ${item.title}`, url: `${repoLink}/${item.pull_request ? 'pulls' : 'issues'}/${item.number}`}];
  });
}

export function readAllIssues(data: unknown, except: string): PaletteResult[] {
  if (!Array.isArray(data)) throw new Error('Invalid issues');
  return data.filter(isRecord).flatMap((item): PaletteResult[] => {
    if (typeof item.number !== 'number' || typeof item.title !== 'string' || !isRecord(item.repository)) return [];
    const repo = item.repository.full_name;
    if (typeof repo !== 'string' || repo === except) return []; // this repository has its own section
    return [{section: 'elsewhere', label: `#${item.number} ${item.title}`, detail: repo, url: `${window.config.appSubUrl}/${repo}/${item.pull_request ? 'pulls' : 'issues'}/${item.number}`}];
  });
}
