import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';
import {openQuickAddDialog} from './task-quick-add.ts';

function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  return Boolean(target.closest('input, textarea, select, [contenteditable="true"], dialog[open]'));
}

let peekDialog: HTMLDialogElement | null = null;

function ensurePeekDialog(): HTMLDialogElement {
  if (peekDialog) return peekDialog;
  const dialog = document.createElement('dialog');
  dialog.id = 'task-peek-dialog';
  dialog.className = 'task-modal-dialog task-peek-dialog';
  dialog.innerHTML = `
    <div class="task-modal-header">
      <div class="flex-text-inline tw-min-w-0">
        <strong class="js-peek-title gt-ellipsis"></strong>
        <span class="js-peek-state ui tiny label"></span>
      </div>
      <div class="flex-text-inline">
        <a class="ui mini basic button js-peek-open" href="#">Open full</a>
        <button type="button" class="btn task-modal-close" aria-label="Close">&times;</button>
      </div>
    </div>
    <div class="task-peek-meta js-peek-meta"></div>
    <div class="task-peek-body markup js-peek-body"></div>
    <div class="task-peek-subs js-peek-subs"></div>
  `;
  document.body.append(dialog);
  dialog.querySelector('.task-modal-close')!.addEventListener('click', () => dialog.close());
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) dialog.close();
  });
  peekDialog = dialog;
  return dialog;
}

const peekCache = new Map<string, {ts: number; data: Record<string, any>}>();
const PEEK_CACHE_TTL_MS = 10_000;

async function openIssuePeek(peekURL: string) {
  const dialog = ensurePeekDialog();
  const titleEl = dialog.querySelector<HTMLElement>('.js-peek-title')!;
  const stateEl = dialog.querySelector<HTMLElement>('.js-peek-state')!;
  const openLink = dialog.querySelector<HTMLAnchorElement>('.js-peek-open')!;
  const metaEl = dialog.querySelector<HTMLElement>('.js-peek-meta')!;
  const bodyEl = dialog.querySelector<HTMLElement>('.js-peek-body')!;
  const subsEl = dialog.querySelector<HTMLElement>('.js-peek-subs')!;

  const renderPeek = (data: Record<string, any>) => {
    titleEl.textContent = `#${data.index} ${data.title}`;
    stateEl.textContent = data.state;
    openLink.href = data.url;

    const metaParts: string[] = [];
    if (data.priority > 0) metaParts.push(`Priority: ${data.priority_label}`);
    if (data.due_date) metaParts.push(`Due: ${data.due_date}`);
    if (Array.isArray(data.assignees) && data.assignees.length > 0) metaParts.push(`Assignees: ${data.assignees.join(', ')}`);
    if (data.parent) metaParts.push(`Parent: #${data.parent.number} ${data.parent.title}`);
    if (data.agent?.agent) metaParts.push(`Agent: ${data.agent.agent}`);
    metaEl.textContent = metaParts.join(' · ') || 'No metadata set.';

    bodyEl.innerHTML = data.body_html || '<p class="tw-text-text-light">No description.</p>';
    subsEl.textContent = '';

    if (Array.isArray(data.sub_issues) && data.sub_issues.length > 0) {
      const heading = document.createElement('div');
      heading.className = 'tw-font-semibold tw-mb-2';
      heading.textContent = `Sub-issues (${data.sub_completed}/${data.sub_issues.length})`;
      subsEl.append(heading);
      const ul = document.createElement('ul');
      ul.className = 'task-sub-list';
      for (const sub of data.sub_issues) {
        const li = document.createElement('li');
        li.className = 'task-sub-row';
        const a = document.createElement('a');
        a.href = sub.html_url;
        a.className = 'muted';
        a.textContent = `[${sub.state}] #${sub.number} ${sub.title}`;
        li.append(a);
        ul.append(li);
      }
      subsEl.append(ul);
    }
  };

  const cached = peekCache.get(peekURL);
  if (cached && Date.now() - cached.ts < PEEK_CACHE_TTL_MS) {
    renderPeek(cached.data);
    dialog.showModal();
    return;
  }

  titleEl.textContent = 'Loading...';
  bodyEl.textContent = '';
  metaEl.textContent = '';
  subsEl.textContent = '';
  dialog.showModal();

  try {
    const resp = await GET(peekURL);
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    const data = await resp.json();
    peekCache.set(peekURL, {ts: Date.now(), data});
    renderPeek(data);
  } catch (err) {
    titleEl.textContent = 'Unable to load issue';
    bodyEl.textContent = String(err);
  }
}

export function formatIssueBranchName(index: number, title: string, issueType = ''): string {
  const prefix = issueType && /^[a-z]+$/.test(issueType) ? issueType : 'issue';
  const slug = title.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 48);
  return `${prefix}/${index}${slug ? `-${slug}` : ''}`;
}

export function initTaskManagement() {
  document.addEventListener('click', async (e) => {
    const copyBtn = (e.target as Element).closest<HTMLElement>('.js-task-copy-branch');
    if (copyBtn) {
      e.preventDefault();
      const name = formatIssueBranchName(
        Number(copyBtn.getAttribute('data-issue-index') || '0'),
        copyBtn.getAttribute('data-issue-title') || '',
        copyBtn.getAttribute('data-issue-type') || '',
      );
      try {
        await navigator.clipboard.writeText(name);
        showInfoToast(`Copied branch: ${name}`);
      } catch {
        showInfoToast(name);
      }
      return;
    }

    const btn = (e.target as Element).closest<HTMLElement>('.js-task-quick-add-trigger');
    if (!btn) return;
    e.preventDefault();
    openQuickAddDialog({
      url: btn.getAttribute('data-quick-add-url')!,
      projectId: btn.getAttribute('data-project-id') || undefined,
      columnId: btn.getAttribute('data-column-id') || undefined,
    });
  });

  document.addEventListener('change', async (e) => {
    const select = (e.target as Element).closest<HTMLSelectElement>('.js-task-priority-select');
    if (select) {
      const url = select.getAttribute('data-url')!;
      const fd = new FormData();
      fd.set('priority', select.value);
      select.disabled = true;
      try {
        const resp = await POST(url, {data: fd});
        if (!resp.ok) throw new Error(`Failed (${resp.status})`);
        const data = await resp.json();
        select.setAttribute('data-priority', String(data.priority));
        showInfoToast(`Priority set to ${data.priority_label}`);
      } catch (err) {
        showErrorToast(String(err));
      } finally {
        select.disabled = false;
      }
      return;
    }

    const metaSelect = (e.target as Element).closest<HTMLSelectElement>('.js-task-meta-select');
    if (metaSelect) {
      const url = metaSelect.getAttribute('data-url')!;
      const field = metaSelect.getAttribute('data-field')!;
      const fd = new FormData();
      fd.set(field, metaSelect.value);
      metaSelect.disabled = true;
      try {
        const resp = await POST(url, {data: fd});
        if (!resp.ok) throw new Error(`Failed (${resp.status})`);
        showInfoToast('Updated issue details');
      } catch (err) {
        showErrorToast(String(err));
      } finally {
        metaSelect.disabled = false;
      }
      return;
    }

    const colSelect = (e.target as Element).closest<HTMLSelectElement>('.js-project-column-select');
    if (colSelect) {
      const projectLink = colSelect.getAttribute('data-project-link')!;
      const issueId = Number(colSelect.getAttribute('data-issue-id'));
      const targetColumnId = colSelect.value;
      colSelect.disabled = true;
      try {
        const resp = await POST(`${projectLink}/${targetColumnId}/move`, {
          data: {issueID: issueId, prevIssueID: 0},
        });
        if (!resp.ok) throw new Error(`Failed (${resp.status})`);
        showInfoToast('Moved issue to column');
      } catch (err) {
        showErrorToast(String(err));
      } finally {
        colSelect.disabled = false;
      }
    }
  });

  let focusedIdx = -1;
  let pendingChord = '';
  let chordTimer: ReturnType<typeof setTimeout> | undefined;
  document.addEventListener('keydown', async (e) => {
    if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key === '.') {
      const copyBtn = document.querySelector<HTMLElement>('.js-task-copy-branch');
      if (copyBtn) {
        e.preventDefault();
        copyBtn.click();
      }
      return;
    }
    if (e.metaKey || e.ctrlKey || e.altKey || isTypingTarget(e.target)) return;

    if (pendingChord === 'g') {
      pendingChord = '';
      clearTimeout(chordTimer);
      const repoLink = document.querySelector<HTMLDialogElement>('#forge-palette')?.getAttribute('data-repo-link') || '';
      const base = window.config.appSubUrl;
      if (e.key === 'i') {
        e.preventDefault();
        window.location.href = `${base}/inbox`;
        return;
      }
      if (e.key === 'p' && repoLink) {
        e.preventDefault();
        window.location.href = `${repoLink}/projects`;
        return;
      }
      if (e.key === 't' && repoLink) {
        e.preventDefault();
        window.location.href = `${repoLink}/issues`;
        return;
      }
    }
    if (e.key === 'g') {
      pendingChord = 'g';
      clearTimeout(chordTimer);
      chordTimer = setTimeout(() => { pendingChord = ''; }, 800);
      return;
    }

    if (e.key === 'c') {
      const trigger = document.querySelector<HTMLElement>('.js-task-quick-add-trigger');
      if (trigger) {
        e.preventDefault();
        openQuickAddDialog({url: trigger.getAttribute('data-quick-add-url')!});
      }
      return;
    }

    const rows = Array.from(document.querySelectorAll<HTMLElement>('.js-task-list-row'));
    if (rows.length === 0) return;

    const focusRow = (next: number) => {
      for (const r of rows) r.classList.remove('task-row-focused');
      focusedIdx = Math.max(0, Math.min(rows.length - 1, next));
      const row = rows[focusedIdx]!;
      row.classList.add('task-row-focused');
      row.focus({preventScroll: false});
      row.scrollIntoView({block: 'nearest'});
    };

    if (e.key === 'j') {
      e.preventDefault();
      focusRow(focusedIdx + 1);
    } else if (e.key === 'k') {
      e.preventDefault();
      focusRow(focusedIdx <= 0 ? 0 : focusedIdx - 1);
    } else if (e.key === ' ' && focusedIdx >= 0 && rows[focusedIdx]) {
      e.preventDefault();
      const peekURL = rows[focusedIdx]!.getAttribute('data-issue-peek-url');
      if (peekURL) await openIssuePeek(peekURL);
    } else if (e.key === 'Enter' && focusedIdx >= 0 && rows[focusedIdx]) {
      const link = rows[focusedIdx]!.querySelector<HTMLAnchorElement>('.list-item-large-title');
      if (link) {
        e.preventDefault();
        window.location.href = link.href;
      }
    } else if (e.key === 'p' && focusedIdx >= 0 && rows[focusedIdx]) {
      const row = rows[focusedIdx]!;
      const url = row.getAttribute('data-issue-priority-url');
      if (!url) return;
      e.preventDefault();
      const cur = Number(row.getAttribute('data-issue-priority') || '0');
      const next = (cur + 1) % 5;
      const fd = new FormData();
      fd.set('priority', String(next));
      try {
        const resp = await POST(url, {data: fd});
        if (!resp.ok) return;
        const data = await resp.json();
        row.setAttribute('data-issue-priority', String(data.priority));
        const existingBadge = row.querySelector<HTMLElement>('.task-priority-badge');
        if (data.priority > 0) {
          const badge = existingBadge || document.createElement('span');
          badge.className = `task-priority-badge task-priority-${data.priority}`;
          badge.textContent = data.priority_label.charAt(0).toUpperCase() + data.priority_label.slice(1);
          if (!existingBadge) {
            row.querySelector('.list-item-large-title')?.insertAdjacentElement('afterend', badge);
          }
        } else if (existingBadge) {
          existingBadge.remove();
        }
        peekCache.delete(row.getAttribute('data-issue-peek-url') || '');
        showInfoToast(`#${row.getAttribute('data-issue-index')} priority: ${data.priority_label}`);
      } catch {}
    }
  });
}
