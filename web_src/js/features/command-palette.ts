import {GET} from '../modules/fetch.ts';
import {localUserSettings, paletteRecentKey} from '../modules/user-settings.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import {fileKeywords, pageKeywords} from './palette-keywords.ts';
import {menuPages, paletteRepo, settingsPages} from './palette-pages.ts';
import {searchPalette} from './palette-search.ts';
import type {PalettePage} from './palette-pages.ts';

type Section = 'recent' | 'repositories' | 'files' | 'issues' | 'elsewhere' | 'commands' | 'wider';
export type PaletteResult = {
  label: string;
  section: Section;
  detail?: string;
  keywords?: string;
  found?: boolean; // by the server, which also matches descriptions and comments the label doesn't show
  url?: string;
  key?: string;
  action?: HTMLElement;
};

const sections: Section[] = ['recent', 'repositories', 'files', 'issues', 'elsewhere', 'commands'];

// the best match decides which section comes first. without a query the sections keep their order
export function groupPaletteResults(items: PaletteResult[], query: string): {groups: [Section, PaletteResult[]][], closest: PaletteResult[]} {
  const {matches, closest} = searchPalette(items, query);
  const groups = new Map<Section, PaletteResult[]>();
  for (const section of query.trim() ? [] : sections) groups.set(section, []);
  for (const {item} of matches) {
    if (!groups.has(item.section)) groups.set(item.section, []);
    groups.get(item.section)!.push(item);
  }
  return {groups: [...groups].filter(([, results]) => results.length), closest: closest.map(({item}) => item)};
}

let open: ((query: string) => void) | undefined;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

async function readJSON(url: string, signal: AbortSignal): Promise<unknown> {
  const response = await GET(url, {signal});
  if (!response.ok) throw new Error(`Search failed: ${response.status}`);
  return response.json();
}

function createPalette() {
  const dialog = document.querySelector<HTMLDialogElement>('#forge-palette')!;
  // native modal dialogs make the rest of the page inert and restore focus on close
  document.body.append(dialog);
  const text = (key: string) => dialog.getAttribute(`data-${key}`)!;
  const userID = dialog.getAttribute('data-user-id');
  const repo = paletteRepo(dialog, userID);
  const repoLink = repo?.link ?? '';
  const signedIn = Boolean(userID);
  const repoSearchURL = `${window.config.appSubUrl}/${signedIn ? 'repo/search' : 'api/v1/repos/search'}`;
  const issueSearchURL = signedIn ? `${repoLink}/issues/search` : `${window.config.appSubUrl}/api/v1/repos${repoLink.slice(window.config.appSubUrl.length)}/issues`;
  const allIssuesURL = `${window.config.appSubUrl}/${signedIn ? 'issues/search' : 'api/v1/repos/issues/search'}`;
  const input = document.createElement('input');
  input.id = 'forge-palette-input';
  input.type = 'search';
  input.autocomplete = 'off';
  input.placeholder = dialog.getAttribute('aria-label')!;
  input.setAttribute('aria-label', input.placeholder);
  input.setAttribute('role', 'combobox');
  input.setAttribute('aria-autocomplete', 'list');
  input.setAttribute('aria-controls', 'forge-palette-results');
  input.setAttribute('aria-expanded', 'false');
  const header = document.createElement('div');
  header.className = 'forge-palette-header';
  const scope = document.createElement('span');
  scope.textContent = repo?.name ?? '';
  header.append(input, scope);
  const list = document.createElement('div');
  list.id = 'forge-palette-results';
  list.className = 'forge-palette-results';
  list.setAttribute('role', 'listbox');
  list.setAttribute('aria-label', input.placeholder);
  const status = document.createElement('div');
  status.className = 'forge-palette-status';
  status.setAttribute('role', 'status');
  const hint = document.createElement('div');
  hint.className = 'forge-palette-hint';
  hint.textContent = text('hint');
  dialog.append(header, list, status, hint);

  let results: PaletteResult[] = [];
  let visible: PaletteResult[] = [];
  let selected = 0;
  let controller: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let files: PaletteResult[] | undefined;
  let latest: Promise<PaletteResult[]> | undefined;
  let pages: PalettePage[] = [];
  let pagesLoaded = false;
  let loading = false;
  let openFirst = false; // Enter was pressed before the results were there
  let failed = false;
  let fits = false; // something matches, and isn't only close

  function commands(): PaletteResult[] {
    const base = window.config.appSubUrl;
    const items: PaletteResult[] = [];
    if (signedIn && dialog.hasAttribute('data-planning')) items.push({section: 'commands', label: text('planning'), detail: text('planning-detail'), url: `${base}/planning`});
    if (signedIn) items.push(
      {section: 'commands', label: text('inbox'), detail: text('inbox-detail'), url: `${base}/inbox`},
      {section: 'commands', label: text('notifications'), url: `${base}/notifications`},
    );
    items.push({section: 'commands', label: text('explore'), detail: text('explore-detail'), url: `${base}/explore/repos`});
    if (signedIn) items.push({section: 'commands', label: text('new-repository'), url: `${base}/repo/create`});
    const query = input.value.trim();
    const inRepo = repo && (repo.current || query); // the last repository only takes part in a search
    if (inRepo && signedIn) items.push({section: 'commands', label: text('new-issue'), detail: repo.current ? undefined : repo.name, url: `${repoLink}/issues/new`});
    // only offer repo settings where the page already links to them, which means the viewer may open them
    if (inRepo && repo.pages.some((page) => page.url === `${repoLink}/settings`)) items.push({section: 'commands', label: text('repo-settings'), detail: repo.current ? undefined : repo.name, url: `${repoLink}/settings`});
    if (signedIn) items.push({section: 'commands', label: text('settings'), detail: text('settings-detail'), url: `${base}/user/settings`});
    for (const action of document.querySelectorAll<HTMLElement>('[data-palette-action]')) {
      if (action.matches(':disabled, [aria-disabled="true"]')) continue;
      items.push({section: 'commands', label: action.getAttribute('data-palette-action')!, key: action.getAttribute('data-palette-key') || undefined, action});
    }
    for (const item of items) item.keywords ??= item.url && pageKeywords(item.url);
    if (!query) return items;
    const known = new Set(items.map((item) => item.url));
    for (const page of [...(repo?.pages ?? []), ...menuPages(), ...pages]) {
      if (known.has(page.url)) continue;
      known.add(page.url);
      items.push({section: 'commands', ...page});
    }
    return items;
  }

  // last, so they never sit above something that was found
  function widerSearches(): PaletteResult[] {
    const base = window.config.appSubUrl;
    const query = input.value.trim();
    const items: PaletteResult[] = [];
    if (query) {
      const params = new URLSearchParams({q: query});
      if (dialog.hasAttribute('data-code')) items.push({section: 'wider', label: `${text('code')} “${query}”`, url: `${base}/explore/code?${params}`});
      if (dialog.hasAttribute('data-milestones')) items.push({section: 'wider', label: `${text('milestones')} “${query}”`, url: `${base}/milestones?${params}`});
      items.push({section: 'wider', label: `${text('people')} “${query}”`, url: `${base}/explore/users?${params}`});
    }
    return items;
  }

  function recents(): PaletteResult[] {
    if (!userID) return [];
    try {
      const stored: unknown = JSON.parse(localUserSettings.getString(paletteRecentKey(userID), '[]'));
      if (!Array.isArray(stored)) return [];
      return stored.filter(isRecord).filter((item) => typeof item.label === 'string' && typeof item.url === 'string' && item.url.startsWith('/') && !item.url.startsWith('//') && item.url !== location.pathname + location.search)
        .map((item) => ({section: 'recent', label: String(item.label), url: String(item.url)}));
    } catch {
      return [];
    }
  }

  function select(index: number) {
    selected = index;
    for (const [i, option] of list.querySelectorAll<HTMLElement>('[role="option"]').entries()) {
      option.setAttribute('aria-selected', String(i === selected));
    }
    const option = list.querySelector<HTMLElement>(`#forge-palette-option-${selected}`);
    if (option) {
      input.setAttribute('aria-activedescendant', option.id);
      option.scrollIntoView({block: 'nearest'});
    } else {
      input.removeAttribute('aria-activedescendant');
    }
  }

  function choose(index: number) {
    const result = visible[index];
    if (!result) return;
    dialog.close();
    if (result.action) result.action.click();
    else if (result.url) window.location.assign(result.url);
  }

  function render() {
    list.replaceChildren();
    visible = [];
    const {groups, closest} = groupPaletteResults([...recents(), ...commands(), ...results], input.value);
    const wider = widerSearches();
    const shown: [string, PaletteResult[]][] = [...groups];
    if (closest.length && !loading) shown.push(['closest', closest]);
    if (wider.length) shown.push(['wider', wider]);
    fits = groups.length > 0;
    for (const [section, matches] of shown) {
      const group = document.createElement('div');
      group.setAttribute('role', 'group');
      group.setAttribute('aria-labelledby', `forge-palette-section-${section}`);
      const heading = document.createElement('div');
      heading.id = `forge-palette-section-${section}`;
      heading.className = 'forge-palette-section';
      heading.setAttribute('role', 'presentation');
      heading.textContent = text(section);
      group.append(heading);
      for (const result of matches) {
        const index = visible.length;
        visible.push(result);
        const row = document.createElement('div');
        row.id = `forge-palette-option-${index}`;
        row.className = `forge-palette-option forge-palette-${result.section}`;
        row.setAttribute('role', 'option');
        const label = document.createElement('span');
        label.textContent = result.label;
        if (result.detail) {
          const detail = document.createElement('small');
          detail.textContent = result.detail;
          label.append(detail);
        }
        row.append(label);
        if (result.key) {
          const key = document.createElement('kbd');
          key.textContent = result.key;
          row.append(key);
        }
        row.addEventListener('mousedown', (event) => event.preventDefault());
        row.addEventListener('click', () => choose(index));
        row.addEventListener('mouseenter', () => select(index));
        group.append(row);
      }
      list.append(group);
    }
    status.textContent = failed ? text('error') : loading ? text('loading') : fits || !input.value.trim() ? '' : text('empty');
    select(0);
  }

  function readRepositories(data: unknown): PaletteResult[] {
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

  function readIssues(data: unknown): PaletteResult[] {
    if (!Array.isArray(data)) throw new Error('Invalid issues');
    return data.filter(isRecord).flatMap((item): PaletteResult[] => {
      if (typeof item.number !== 'number' || typeof item.title !== 'string') return [];
      return [{section: 'issues', label: `#${item.number} ${item.title}`, url: `${repoLink}/${item.pull_request ? 'pulls' : 'issues'}/${item.number}`}];
    });
  }

  function readAllIssues(data: unknown): PaletteResult[] {
    if (!Array.isArray(data)) throw new Error('Invalid issues');
    return data.filter(isRecord).flatMap((item): PaletteResult[] => {
      if (typeof item.number !== 'number' || typeof item.title !== 'string' || !isRecord(item.repository)) return [];
      const repo = item.repository.full_name;
      if (typeof repo !== 'string' || repo === scope.textContent) return []; // this repository has its own section
      return [{section: 'elsewhere', label: `#${item.number} ${item.title}`, detail: repo, url: `${window.config.appSubUrl}/${repo}/${item.pull_request ? 'pulls' : 'issues'}/${item.number}`}];
    });
  }

  // the server only finds the exact words, so the latest of everything is also matched here
  async function loadLatest(): Promise<PaletteResult[]> {
    const lists: [string, (data: unknown) => PaletteResult[]][] = [
      [`${repoSearchURL}?sort=updated&order=desc&limit=50${signedIn ? `&priority_owner_id=${userID}` : ''}`, readRepositories],
      [`${allIssuesURL}?state=open&limit=50`, readAllIssues],
    ];
    if (repoLink) lists.push([`${issueSearchURL}?state=all&type=all&limit=50`, readIssues]);
    const {signal} = new AbortController(); // outlives the query it started with
    const loaded = await Promise.allSettled(lists.map(async ([url, read]) => read(await readJSON(url, signal))));
    return loaded.flatMap((list) => list.status === 'fulfilled' ? list.value : []);
  }

  async function loadPages() {
    if (pagesLoaded || !userID) return;
    pagesLoaded = true;
    const base = window.config.appSubUrl;
    const admin = document.querySelector(`a[href="${CSS.escape(`${base}/-/admin`)}"]`);
    // some pages have the same name in each menu, the nearest one comes first
    const menus: [string, string][] = [];
    if (repo?.pages.some((page) => page.url === `${repoLink}/settings`)) menus.push([`${repoLink}/settings`, text('repo-settings')]);
    menus.push([`${base}/user/settings`, text('settings')]);
    if (admin) menus.push([`${base}/-/admin`, admin.textContent.trim()]);
    const loaded = await Promise.allSettled(menus.map(([url, detail]) => settingsPages(url, userID, detail)));
    pages = loaded.flatMap((menu) => menu.status === 'fulfilled' ? menu.value : []);
    if (dialog.open && input.value.trim()) render();
  }

  // the last repository may be gone by now, which is no reason to report an error here
  async function inRepository(load: () => Promise<PaletteResult[]>): Promise<PaletteResult[]> {
    try {
      return await load();
    } catch (error) {
      if (repo?.current) throw error;
      return [];
    }
  }

  async function search(query: string) {
    controller = new AbortController();
    const {signal} = controller;
    const encoded = encodeURIComponent(query.replace(/^#(?=\d+$)/, ''));
    const tasks: Promise<PaletteResult[]>[] = [
      (async () => {
        const data = await readJSON(`${repoSearchURL}?q=${encoded}&limit=6`, signal);
        return readRepositories(data).map((item) => ({...item, found: true}));
      })(),
    ];
    if (repo?.treeURL) tasks.push(inRepository(async () => {
      if (!files) {
        const data = await readJSON(repo.treeURL, signal);
        if (!Array.isArray(data) || data.some((item) => typeof item !== 'string')) throw new Error('Invalid files');
        files = data.map((file: string) => ({section: 'files', label: file, detail: repo.current ? undefined : repo.name, keywords: fileKeywords(file), url: `${repoLink}/src/${repo.ref}/${pathEscapeSegments(file)}`}));
      }
      const {matches, closest} = searchPalette(files, query);
      return [...matches, ...closest].slice(0, 6).map(({item}) => item);
    }));
    if (repoLink) tasks.push(inRepository(async () => {
      const data = await readJSON(`${issueSearchURL}?q=${encoded}&state=all&type=all&limit=6`, signal);
      return readIssues(data).map((item) => ({...item, found: true}));
    }));
    tasks.push((async () => {
      const data = await readJSON(`${allIssuesURL}?q=${encoded}&state=all&limit=10`, signal);
      return readAllIssues(data).map((item) => ({...item, found: true}));
    })());
    latest ??= loadLatest();
    const [near, ...responses] = await Promise.allSettled([latest, ...tasks]);
    if (signal.aborted) return;
    const found = responses.flatMap((response) => response.status === 'fulfilled' ? response.value : []);
    const known = new Set(found.map((item) => item.url));
    results = [...found, ...(near.status === 'fulfilled' ? near.value : []).filter((item) => !known.has(item.url))];
    failed = responses.some((response) => response.status === 'rejected');
    loading = false;
    render();
    if (openFirst && fits) choose(0);
  }

  function updateSearch() {
    clearTimeout(timer);
    controller?.abort();
    results = [];
    failed = false;
    openFirst = false;
    const query = input.value.trim();
    loading = Boolean(query);
    render();
    if (!query) return;
    loadPages();
    timer = setTimeout(() => search(query), 180);
  }
  input.addEventListener('input', updateSearch);
  dialog.addEventListener('keydown', (event) => {
    if (event.isComposing) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      dialog.close();
    } else if (['ArrowDown', 'ArrowUp', 'Tab'].includes(event.key)) {
      event.preventDefault();
      if (!visible.length) return;
      const direction = event.key === 'ArrowUp' || (event.key === 'Tab' && event.shiftKey) ? -1 : 1;
      let index = (selected + direction + visible.length) % visible.length;
      if (event.key === 'Tab') {
        while (index !== selected && visible[index].section === visible[selected].section) index = (index + direction + visible.length) % visible.length;
      }
      openFirst = false;
      select(index);
      input.focus();
    } else if (event.key === 'Enter') {
      event.preventDefault();
      if (loading && !selected) openFirst = true;
      else choose(selected);
    }
    event.stopPropagation();
  });
  dialog.addEventListener('click', (event) => {
    const rect = dialog.getBoundingClientRect();
    if (event.target === dialog && (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom)) dialog.close();
  });
  dialog.addEventListener('close', () => {
    clearTimeout(timer);
    controller?.abort();
    input.setAttribute('aria-expanded', 'false');
  });
  return (query: string) => {
    if (dialog.open) return;
    input.value = query;
    results = [];
    loading = false;
    failed = false;
    dialog.showModal();
    input.setAttribute('aria-expanded', 'true');
    updateSearch();
    input.focus();
  };
}

export function openCommandPalette(query = '') {
  open ||= createPalette();
  open(query);
}
