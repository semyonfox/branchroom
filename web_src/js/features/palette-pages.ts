import {GET} from '../modules/fetch.ts';
import {parseDom} from '../utils.ts';
import {pageKeywords} from './palette-keywords.ts';

export type PalettePage = {label: string, url: string, detail?: string, keywords?: string};

function readLinks(root: ParentNode, selector: string, detail?: string): PalettePage[] {
  const pages: PalettePage[] = [];
  for (const link of root.querySelectorAll<HTMLAnchorElement>(selector)) {
    const url = link.getAttribute('href')!;
    if (!url.startsWith('/') || url.startsWith('//') || link.target === '_blank') continue;
    const copy = link.cloneNode(true) as HTMLElement;
    for (const extra of copy.querySelectorAll('.forge-tab-count, svg')) extra.remove();
    const label = copy.textContent.trim().replace(/\s+/g, ' ');
    if (label) pages.push({label, url, detail, keywords: pageKeywords(url)});
  }
  return pages;
}

// the menus only link to what the viewer may open
export function menuPages(repoName: string): PalettePage[] {
  return [
    ...readLinks(document, '.forge-repo-tabs a.item[href]', repoName),
    ...readLinks(document, '#navbar a.item[href]'),
  ];
}

// reads a settings menu from its own page, so its links, names and permissions exist in one place. kept for the tab's lifetime
export async function settingsPages(url: string, userID: string, detail: string): Promise<PalettePage[]> {
  const key = `palette-pages:${userID}:${document.documentElement.lang}:${url}`;
  const stored = sessionStorage.getItem(key);
  if (stored) return JSON.parse(stored) as PalettePage[];
  const response = await GET(url);
  if (!response.ok) return [];
  const pages = readLinks(parseDom(await response.text(), 'text/html'), '.flex-container-nav a.item[href]', detail);
  if (pages.length) sessionStorage.setItem(key, JSON.stringify(pages));
  return pages;
}
