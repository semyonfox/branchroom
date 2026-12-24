import {localUserSettings, paletteRecentKey} from '../modules/user-settings.ts';
import {sleep} from '../utils.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import {goToControl, pageControls} from './palette-controls.ts';
import {fileKeywords, pageKeywords} from './palette-keywords.ts';
import {controlsOn, menuPages, pagesWithControls, paletteRepo, settingsPages} from './palette-pages.ts';
import {isRecord, readAllIssues, readIssues, readJSON, readRepositories} from './palette-results.ts';
import {searchPalette} from './palette-search.ts';
import type {PaletteControl} from './palette-controls.ts';
import type {PalettePage} from './palette-pages.ts';

type Section = 'recent' | 'page' | 'repositories' | 'files' | 'issues' | 'elsewhere' | 'commands' | 'wider';
export type PaletteResult = {
  label: string;
  section: Section;
  detail?: string;
  keywords?: string;
  found?: boolean; // by the server, which also matches descriptions and comments the label doesn't show
  secondary?: boolean;
  near?: boolean;
  url?: string;
  key?: string;
  action?: HTMLElement;
  control?: PaletteControl;
};

const sections: Section[] = ['recent', 'page', 'repositories', 'files', 'issues', 'elsewhere', 'commands'];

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
  let pagesLoading: Promise<void> | undefined;
  let onPage: PaletteResult[] | undefined;
  let loading = false;
  let answered = false; // the searches are back, only other pages may still be read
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
    onPage ??= pageControls(document).filter(({el}) => !el.closest('[data-palette-action]')).map((control) => ({section: 'page', label: control.label, detail: control.under || undefined, control, near: true}));
    items.push(...onPage);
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
    if (result.control) goToControl(result.control);
    else if (result.action?.matches('[type="submit"]')) result.action.focus();
    else if (result.action) result.action.click();
    else if (result.url) window.location.assign(result.url);
  }

  function render() {
    const chosen = selected > 0 ? visible[selected] : undefined; // stays chosen when more results arrive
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
    const again = chosen ? visible.findIndex((item) => item.label === chosen.label && item.url === chosen.url && item.control === chosen.control) : 0;
    select(again > 0 ? again : fits || !closest.length ? 0 : -1); // Enter shouldn't open something that only looks similar
  }

  // the server only finds the exact words, so the latest of everything is also matched here
  async function loadLatest(): Promise<PaletteResult[]> {
    const lists: [string, (data: unknown) => PaletteResult[]][] = [
      [`${repoSearchURL}?sort=updated&order=desc&limit=50${signedIn ? `&priority_owner_id=${userID}` : ''}`, readRepositories],
      [`${allIssuesURL}?state=open&limit=50`, (data) => readAllIssues(data, scope.textContent)],
    ];
    if (repoLink) lists.push([`${issueSearchURL}?state=all&type=all&limit=50`, (data) => readIssues(data, repoLink)]);
    const {signal} = new AbortController(); // outlives the query it started with
    const loaded = await Promise.allSettled(lists.map(async ([url, read]) => read(await readJSON(url, signal))));
    return loaded.flatMap((list) => list.status === 'fulfilled' ? list.value : []);
  }

  async function loadPages(user: string) {
    const base = window.config.appSubUrl;
    const admin = document.querySelector(`#navbar a[href="${CSS.escape(`${base}/-/admin`)}"]`);
    // people can write links too, so only one that is exactly this page is read
    const org = Array.from(document.querySelectorAll('.page-content a[href$="/settings"]')).find((link) => {
      const href = link.getAttribute('href')!;
      return !link.closest('.markup') && href.startsWith(`${base}/org/`) && /^\w[\w.-]*\/settings$/.test(href.slice(base.length + 5));
    });
    // some pages have the same name in each menu, the nearest one comes first
    const menus: [string, string][] = [];
    if (repo?.pages.some((page) => page.url === `${repoLink}/settings`)) menus.push([`${repoLink}/settings`, text('repo-settings')]);
    if (org) menus.push([org.getAttribute('href')!, text('org-settings')]);
    menus.push([`${base}/user/settings`, text('settings')]);
    if (admin) menus.push([`${base}/-/admin`, admin.textContent.trim()]);
    const loaded = await Promise.allSettled(menus.map(([url, detail]) => settingsPages(url, user, detail)));
    const settings = loaded.flatMap((menu) => menu.status === 'fulfilled' ? menu.value : []);
    pages = settings;
    if (dialog.open && input.value.trim()) render();
    const queue = pagesWithControls(settings, repo);
    const found: PalettePage[][] = queue.map(() => []);
    const next = queue.entries();
    await Promise.all(Array.from({length: 4}, async () => {
      for (const [index, page] of next) {
        found[index] = await controlsOn(page, user);
        pages = [...settings, ...found.flat()];
      }
    }));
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

  // nothing that is still being read could fit better
  const isSure = () => answered && fits && visible[0].label.toLowerCase().includes(input.value.trim().toLowerCase());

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
      return readIssues(data, repoLink).map((item) => ({...item, found: true}));
    }));
    tasks.push((async () => {
      const data = await readJSON(`${allIssuesURL}?q=${encoded}&state=all&limit=10`, signal);
      return readAllIssues(data, scope.textContent).map((item) => ({...item, found: true}));
    })());
    latest ??= loadLatest();
    if (userID) pagesLoading ??= loadPages(userID);
    const [near, ...responses] = await Promise.allSettled([latest, ...tasks]);
    if (signal.aborted) return;
    const found = responses.flatMap((response) => response.status === 'fulfilled' ? response.value : []);
    const known = new Set(found.map((item) => item.url));
    results = [...found, ...(near.status === 'fulfilled' ? near.value : []).filter((item) => !known.has(item.url))];
    failed = responses.some((response) => response.status === 'rejected');
    answered = true;
    render();
    if (openFirst && isSure()) return choose(0);
    await Promise.race([pagesLoading, sleep(2000)]);
    if (signal.aborted) return;
    loading = false;
    render();
    if (openFirst && fits) return choose(0);
    await pagesLoading;
    if (!signal.aborted) render();
  }

  function updateSearch() {
    clearTimeout(timer);
    controller?.abort();
    results = [];
    selected = 0;
    failed = false;
    openFirst = false;
    answered = false;
    const query = input.value.trim();
    loading = Boolean(query);
    render();
    if (!query) return;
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
      let index = selected < 0 && direction < 0 ? visible.length - 1 : (selected + direction + visible.length) % visible.length;
      if (event.key === 'Tab') {
        while (index !== selected && visible[index].section === visible[selected]?.section) index = (index + direction + visible.length) % visible.length;
      }
      openFirst = false;
      select(index);
      input.focus();
    } else if (event.key === 'Enter') {
      event.preventDefault();
      if (loading && selected < 1 && !isSure()) openFirst = true;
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
    onPage = undefined; // the page may have changed since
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
