import {GET} from '../modules/fetch.ts';
import {parseDom} from '../utils.ts';
import {pathEscapeSegments} from '../utils/url.ts';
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
export function menuPages(): PalettePage[] {
  return readLinks(document, '#navbar a.item[href]');
}

export type PaletteRepo = {link: string, name: string, treeURL: string, ref: string, pages: PalettePage[], current: boolean};

const lastRepoKey = (userID: string) => `palette-repo:${window.config.appSubUrl}:${userID}`;

function currentRepo(dialog: HTMLElement): PaletteRepo | null {
  const link = dialog.getAttribute('data-repo-link');
  if (!link) return null;
  const name = link.slice(window.config.appSubUrl.length + 1);
  const branch = dialog.getAttribute('data-default-branch');
  const ref = branch ? `branch/${pathEscapeSegments(branch)}` : '';
  return {link, name, ref, treeURL: ref && `${link}/tree-list/${ref}`, pages: readLinks(document, '.forge-repo-tabs a.item[href]', name), current: true};
}

// people go on searching in the repository they came from, from their settings or inbox too
export function rememberRepo(dialog: HTMLElement, userID: string) {
  const repo = currentRepo(dialog);
  if (repo) sessionStorage.setItem(lastRepoKey(userID), JSON.stringify({...repo, current: false}));
}

export function paletteRepo(dialog: HTMLElement, userID: string | null): PaletteRepo | null {
  const repo = currentRepo(dialog);
  if (!repo) return userID ? JSON.parse(sessionStorage.getItem(lastRepoKey(userID)) || 'null') as PaletteRepo | null : null;
  const finder = document.querySelector('[data-tree-list-url]'); // the branch on this page
  if (finder) {
    repo.treeURL = finder.getAttribute('data-tree-list-url')!;
    repo.ref = finder.getAttribute('data-current-ref-name-sub-url') || repo.ref;
  }
  return repo;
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
