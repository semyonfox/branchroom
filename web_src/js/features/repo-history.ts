import {createElementFromAttrs, hideElem, isPlainClick, showElem} from '../utils/dom.ts';
import {parseDom} from '../utils.ts';
import {GET} from '../modules/fetch.ts';
import {errorMessage} from '../modules/errors.ts';
import {showErrorToast} from '../modules/toast.ts';

// below this width a commit opens on its own page
const wideScreen = window.matchMedia('(min-width: 1200px)');

/** shows a commit's files and diff beside the graph */
export function initRepoHistory() {
  const panes = document.querySelector<HTMLElement>('.git-history-panes');
  if (!panes) return;
  const detail = panes.querySelector<HTMLElement>('#git-history-detail')!;
  const title = detail.querySelector<HTMLElement>('#git-history-title')!;
  const files = detail.querySelector<HTMLElement>('#git-history-files')!;
  const diff = detail.querySelector<HTMLElement>('#git-history-diff')!;
  const commitLink = panes.getAttribute('data-commit-link')!;
  let shown = '';

  const setUrl = (sha: string) => {
    const url = new URL(window.location.href);
    if (sha) url.searchParams.set('commit', sha);
    else url.searchParams.delete('commit');
    url.hash = '';
    window.history.pushState(null, '', url);
  };

  const close = () => {
    const row = shown && panes.querySelector<HTMLElement>(`#commit-${shown}`);
    shown = '';
    if (row) {
      row.classList.remove('active');
      row.querySelector<HTMLElement>('a')?.focus();
    }
    hideElem(detail);
    panes.classList.remove('has-detail', 'fluid', 'padded');
  };

  const show = async (sha: string) => {
    if (shown === sha) return;
    const link = `${commitLink}/${sha}`;
    shown = sha;
    for (const row of panes.querySelectorAll('#rev-list li.active')) row.classList.remove('active');
    const row = panes.querySelector<HTMLElement>(`#commit-${sha}`);
    row?.classList.add('active');
    title.textContent = row?.querySelector('.message')?.textContent.trim() || sha.substring(0, 10);
    detail.querySelector('#git-history-open')!.setAttribute('href', link);
    files.replaceChildren();
    diff.replaceChildren();
    diff.classList.add('is-loading');
    panes.classList.add('has-detail', 'fluid', 'padded');
    showElem(detail);
    detail.focus({preventScroll: true});
    try {
      const resp = await GET(`${link}?file-only=true`);
      if (!resp.ok) throw new Error(resp.statusText);
      const boxes = parseDom(await resp.text(), 'text/html').querySelector('#diff-file-boxes');
      if (shown !== sha) return; // another commit was picked while this one loaded
      if (!boxes) {
        diff.textContent = diff.getAttribute('data-text-empty');
        return;
      }
      boxes.querySelector('#diff-incomplete')?.replaceWith(createElementFromAttrs('a', {href: link}, diff.getAttribute('data-text-more')!));
      for (const el of boxes.querySelectorAll('[data-href^="?"]')) {
        el.setAttribute('data-href', link + el.getAttribute('data-href')!); // they are relative to the commit page
      }
      for (const box of boxes.querySelectorAll('.diff-file-box')) {
        const name = box.getAttribute('data-new-filename')!;
        files.append(createElementFromAttrs('a', {href: `#${box.id}`, class: 'gt-ellipsis', title: name}, name));
      }
      diff.replaceChildren(boxes);
    } catch (error) {
      if (shown === sha) showErrorToast(errorMessage(error));
    } finally {
      if (shown === sha) diff.classList.remove('is-loading');
    }
  };

  const syncFromUrl = () => {
    const sha = new URLSearchParams(window.location.search).get('commit') ?? '';
    if (/^[a-f0-9]{40,64}$/.test(sha)) show(sha);
    else if (shown) close();
  };

  panes.addEventListener('click', (e) => {
    if (!wideScreen.matches || !isPlainClick(e)) return;
    const row = (e.target as Element).closest<HTMLElement>('#rev-list li[id^="commit-"]');
    if (!row) return;
    const sha = row.id.substring('commit-'.length);
    const link = (e.target as Element).closest('a, button');
    if (link && link.getAttribute('href') !== `${commitLink}/${sha}`) return;
    e.preventDefault();
    if (shown === sha) return;
    setUrl(sha);
    show(sha);
  });
  detail.querySelector('#git-history-close')!.addEventListener('click', () => {
    close();
    setUrl('');
  });
  window.addEventListener('popstate', syncFromUrl);
  syncFromUrl();
}
