import {GET} from '../modules/fetch.ts';
import {parseDom} from '../utils.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import {controlLink, pageControls} from './palette-controls.ts';
import {pageKeywords} from './palette-keywords.ts';
import {isRecord} from './palette-results.ts';

export type PalettePage = {label: string, url: string, detail?: string, keywords?: string, secondary?: boolean};

const isLocal = (url: string) => /^\/(?![/\\])/.test(url);

function readStored(key: string): PalettePage[] | null {
  try {
    const stored: unknown = JSON.parse(sessionStorage.getItem(key) ?? 'null');
    if (!Array.isArray(stored)) return null;
    return stored.filter((item): item is PalettePage => isRecord(item) && typeof item.label === 'string' && typeof item.url === 'string' && isLocal(item.url));
  } catch {
    return null;
  }
}

function store(key: string, value: unknown) {
  try {
    sessionStorage.setItem(key, JSON.stringify(value));
  } catch {} // full or turned off, then it is read again next time
}

function readLinks(root: ParentNode, selector: string, detail?: string): PalettePage[] {
  const pages: PalettePage[] = [];
  for (const link of root.querySelectorAll<HTMLAnchorElement>(selector)) {
    const url = link.getAttribute('href')!;
    if (!isLocal(url) || link.target === '_blank') continue;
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
  if (repo) store(lastRepoKey(userID), {...repo, current: false});
}

export function forgetPages() {
  for (const key of Object.keys(sessionStorage)) {
    if (key.startsWith('palette-')) sessionStorage.removeItem(key);
  }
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
  const stored = readStored(key);
  if (stored) return stored;
  const response = await GET(url);
  if (!response.ok) return [];
  const pages = readLinks(parseDom(await response.text(), 'text/html'), '.flex-container-nav a.item[href]', detail);
  if (pages.length) store(key, pages);
  return pages;
}

// a repository's own dialogs are on these pages, the rest of them is what people wrote
const repoPages = ['', '/issues', '/labels', '/milestones', '/pulls', '/branches', '/tags', '/releases', '/projects', '/wiki', '/actions'];

export function pagesWithControls(settings: PalettePage[], repo: PaletteRepo | null): PalettePage[] {
  const pages = repo ? repoPages.map((path) => ({label: '', url: repo.link + path, detail: repo.name})) : [];
  // opening the runners page makes a registration token, so it is only opened by people. the others are slow and have nothing to set
  return [...settings.filter((page) => !/\/(?:actions\/runners|monitor\/stacktrace|monitor\/stats|self_check|health)$/.test(page.url)), ...pages].filter((page) => page.url !== window.location.pathname);
}

// what can be opened or set on another page, read from that page like the menus above
export async function controlsOn(page: PalettePage, userID: string): Promise<PalettePage[]> {
  const key = `palette-controls:${userID}:${document.documentElement.lang}:${page.url}`;
  const stored = readStored(key);
  if (stored) return stored;
  let content: string;
  try {
    const response = await GET(page.url);
    content = response.ok ? await response.text() : '';
  } catch {
    return []; // the other pages can still be searched
  }
  const found: PalettePage[] = [];
  for (const control of pageControls(parseDom(content, 'text/html'))) {
    const {el, label, under} = control;
    if (label === page.label || (!page.label && !el.matches('.button, .show-modal'))) continue;
    const href = el.matches('a:not(.show-modal, .link-action, [href^="#"])') ? el.getAttribute('href') : null;
    if (href && !isLocal(href)) continue;
    found.push({label, detail: [page.detail, page.label, under].filter(Boolean).join(' › '), url: href || controlLink(page.url, control), secondary: true});
  }
  store(key, found);
  return found;
}
