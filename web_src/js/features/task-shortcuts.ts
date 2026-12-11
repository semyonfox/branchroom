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

export function initTaskManagement() {
  // Quick add trigger buttons (issue list & project board columns)
  document.addEventListener('click', (e) => {
    const btn = (e.target as Element).closest<HTMLElement>('.js-task-quick-add-trigger');
    if (!btn) return;
    e.preventDefault();
    openQuickAddDialog({
      url: btn.getAttribute('data-quick-add-url')!,
      projectId: btn.getAttribute('data-project-id') || undefined,
      columnId: btn.getAttribute('data-column-id') || undefined,
    });
  });

  // Inline priority <select> (issue sidebar & project table)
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
        showInfoToast(`Priority set to ${data.priority_label}`);
      } catch (err) {
        showErrorToast(String(err));
      } finally {
        select.disabled = false;
      }
      return;
    }

    // Inline project column <select> (project table view)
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

  // Keyboard shortcuts on issue list: j/k navigate, Enter open, Space peek, p cycle priority, c quick add
  let focusedIdx = -1;
  document.addEventListener('keydown', async (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey || isTypingTarget(e.target)) return;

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
      } catch { /* ignore */ }
    }
  });
}
