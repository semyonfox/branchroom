import {POST} from '../modules/fetch.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';
import {openQuickAddDialog} from './task-quick-add.ts';
import {
  invalidatePeekCache,
  isObject,
  openIssuePeek,
  peekDialogOpen,
  priorityLabel,
  priorityText,
  type PeekPreview,
} from './task-peek.ts';

function isTextEntry(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  const field = target.closest('textarea, select, [contenteditable="true"], input');
  if (!field) return false;
  if (field instanceof HTMLInputElement && (field.type === 'checkbox' || field.type === 'radio')) return false;
  return true;
}

// Enter and Space belong to whatever control has focus, rows only use them when the row itself is focused
function isControl(target: EventTarget | null): boolean {
  return target instanceof Element && !target.matches('.js-task-list-row') &&
    Boolean(target.closest('a[href], button, summary, label, input, [role="button"], [role="link"], [role="checkbox"]'));
}

function isTypingTarget(target: EventTarget | null, key: string): boolean {
  if (isTextEntry(target)) return true;
  if (peekDialogOpen()) return key !== 'j' && key !== 'k';
  if (!(target instanceof Element)) return false;
  return Boolean(target.closest('dialog[open]'));
}

type PriorityResponse = {priority: number; priority_label: string};

function isPriorityResponse(value: unknown): value is PriorityResponse {
  if (!isObject(value)) return false;
  return typeof value.priority === 'number' && typeof value.priority_label === 'string';
}

export function formatIssueBranchName(index: number, title: string, issueType = ''): string {
  const prefix = issueType && /^[a-z]+$/.test(issueType) ? issueType : 'issue';
  const slug = title.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 48);
  return `${prefix}/${index}${slug ? `-${slug}` : ''}`;
}

function branchNameForIssue(button: Element) {
  return formatIssueBranchName(
    Number(button.getAttribute('data-issue-index')),
    button.getAttribute('data-issue-title')!,
    button.getAttribute('data-issue-type')!,
  );
}

async function copyBranchName(name: string) {
  try {
    await navigator.clipboard.writeText(name);
    showInfoToast(`Copied branch: ${name}`);
  } catch {
    showInfoToast(name);
  }
}

function paintRowPriority(row: HTMLElement, priority: number, label: string) {
  row.setAttribute('data-issue-priority', String(priority));
  const existingBadge = row.querySelector<HTMLElement>('.task-priority-badge');
  const text = priorityText(label);
  if (priority > 0 && text !== '') {
    const badge = existingBadge ?? document.createElement('span');
    badge.className = `task-priority-badge task-priority-${priority}`;
    badge.textContent = text;
    if (!existingBadge) {
      const anchor = row.querySelector('.list-item-large-title');
      if (anchor) anchor.insertAdjacentElement('afterend', badge);
      else row.append(badge);
    }
    return;
  }
  existingBadge?.remove();
}

function listRowForPriorityURL(url: string): HTMLElement | null {
  for (const row of document.querySelectorAll<HTMLElement>('.js-task-list-row')) {
    if (row.getAttribute('data-issue-priority-url') === url) return row;
  }
  return null;
}

function rowIndexFromTarget(rows: HTMLElement[], target: EventTarget | null, current: number): number {
  if (!(target instanceof Element)) return current;
  const row = target.closest<HTMLElement>('.js-task-list-row');
  if (!row) return current;
  const idx = rows.indexOf(row);
  return idx >= 0 ? idx : current;
}

function rowPreview(row: HTMLElement): PeekPreview {
  return {
    index: row.getAttribute('data-issue-index') || '',
    title: row.querySelector('.list-item-large-title')?.textContent?.trim() || '',
  };
}

function initTaskBranch() {
  const form = document.querySelector<HTMLFormElement>('#task-branch form');
  if (!form) return;
  const issue = document.querySelector<HTMLElement>('.js-task-copy-branch')!;
  const source = form.querySelector<HTMLSelectElement>('#task-branch-source')!;
  const input = form.querySelector<HTMLInputElement>('#task-branch-name')!;
  const name = branchNameForIssue(issue);
  const existing = new Set(Array.from(source.options, (option) => option.text));
  input.value = name;
  for (let i = 2; existing.has(input.value); i++) input.value = `${name}-${i}`;
  input.setSelectionRange(0, 0);
  form.addEventListener('submit', () => {
    form.action = form.getAttribute('data-base-action')! + source.value;
  });
}

// assigns the issue to the user or takes them off it, or closes or reopens it, then reloads the list
async function assignOrClose(row: HTMLElement, assign: boolean, neighbour: HTMLElement | undefined) {
  const issueId = row.querySelector('.issue-checkbox')?.getAttribute('data-issue-id');
  const url = row.getAttribute('data-issue-priority-url');
  if (!issueId || !url || row.classList.contains('is-pending')) return;
  const fd = new FormData();
  fd.set('issue_ids', issueId);
  if (assign) {
    fd.set('action', 'attach');
    fd.set('id', document.querySelector('#forge-palette')!.getAttribute('data-user-id')!);
  } else {
    fd.set('action', row.querySelector('.octicon-issue-closed, .octicon-git-pull-request-closed') ? 'open' : 'close');
  }
  row.classList.add('is-pending');
  try {
    const resp = await POST(`${url.replace(/\/\d+\/priority$/, '')}${assign ? '/assignee' : '/status'}`, {data: fd});
    if (resp.status === 400) throw new Error(((await resp.json()) as {errorMessage: string}).errorMessage);
    if (!resp.ok) throw new Error(`Failed (${resp.status})`);
    const stay = assign ? row : neighbour;
    if (stay) sessionStorage.setItem('task-list-row', stay.getAttribute('data-issue-index')!);
    window.location.reload();
  } catch (err) {
    row.classList.remove('is-pending');
    showErrorToast(String(err));
  }
}

export function initTaskManagement() {
  initTaskBranch();
  document.addEventListener('click', (e) => {
    const copyBtn = (e.target as Element).closest<HTMLElement>('.js-task-copy-branch');
    if (copyBtn) {
      e.preventDefault();
      copyBranchName(branchNameForIssue(copyBtn));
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
      const previous = select.getAttribute('data-priority') ?? '0';
      const nextValue = select.value;
      const row = listRowForPriorityURL(url);
      const previousRow = row?.getAttribute('data-issue-priority') ?? previous;
      select.setAttribute('data-priority', nextValue);
      select.classList.add('is-pending');
      if (row) paintRowPriority(row, Number(nextValue), priorityLabel(Number(nextValue)));
      const fd = new FormData();
      fd.set('priority', nextValue);
      select.disabled = true;
      try {
        const resp = await POST(url, {data: fd});
        if (!resp.ok) throw new Error(`Failed (${resp.status})`);
        const data: unknown = await resp.json();
        if (!isPriorityResponse(data)) throw new Error('Failed to set priority');
        select.setAttribute('data-priority', String(data.priority));
        if (row) paintRowPriority(row, data.priority, data.priority_label);
        invalidatePeekCache(url.replace(/\/priority$/, '/peek'));
      } catch (err) {
        select.value = previous;
        select.setAttribute('data-priority', previous);
        if (row) paintRowPriority(row, Number(previousRow), priorityLabel(Number(previousRow)));
        showErrorToast(String(err));
      } finally {
        select.classList.remove('is-pending');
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
  // assigning and closing reload the list, so pick up where the keyboard was
  const resumeAt = sessionStorage.getItem('task-list-row');
  if (resumeAt) {
    sessionStorage.removeItem('task-list-row');
    const resumeRows = Array.from(document.querySelectorAll<HTMLElement>('.js-task-list-row'));
    focusedIdx = resumeRows.findIndex((row) => row.getAttribute('data-issue-index') === resumeAt);
    resumeRows[focusedIdx]?.classList.add('task-row-focused');
    resumeRows[focusedIdx]?.focus();
  }
  let chordStart = -Infinity;
  document.addEventListener('keydown', async (e) => {
    if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key === '.') {
      const copyBtn = document.querySelector<HTMLElement>('.js-task-copy-branch');
      if (copyBtn) {
        e.preventDefault();
        copyBtn.click();
      }
      return;
    }
    if (e.metaKey || e.ctrlKey || e.altKey || isTypingTarget(e.target, e.key)) return;
    // "g a" and "g p" go to a page, their second key is not for the row
    if (e.key === 'g') chordStart = e.timeStamp;
    else if (e.timeStamp - chordStart < 1000) return;

    if (e.key === 'c') {
      const trigger = document.querySelector<HTMLElement>('.js-task-quick-add-trigger');
      if (trigger) {
        e.preventDefault();
        trigger.click();
      }
      return;
    }

    const rows = Array.from(document.querySelectorAll<HTMLElement>('.js-task-list-row'));
    if (rows.length === 0) return;
    focusedIdx = rowIndexFromTarget(rows, e.target, focusedIdx);

    const focusRow = (next: number) => {
      for (const r of rows) r.classList.remove('task-row-focused');
      focusedIdx = Math.max(0, Math.min(rows.length - 1, next));
      const row = rows[focusedIdx];
      row.classList.add('task-row-focused');
      if (!peekDialogOpen()) row.focus({preventScroll: false});
      row.scrollIntoView({block: 'nearest'});
      return row;
    };

    if (e.key === 'j' || e.key === 'k') {
      e.preventDefault();
      const row = focusRow(e.key === 'j' ? focusedIdx + 1 : (focusedIdx <= 0 ? 0 : focusedIdx - 1));
      if (!peekDialogOpen()) return;
      const peekURL = row.getAttribute('data-issue-peek-url');
      if (peekURL) return openIssuePeek(peekURL, rowPreview(row));
      return;
    }

    if (focusedIdx < 0 || !rows[focusedIdx]) return;
    if ((e.key === 'Enter' || e.key === ' ') && isControl(e.target)) return;
    const row = rows[focusedIdx];

    if (e.key === ' ') {
      e.preventDefault();
      const peekURL = row.getAttribute('data-issue-peek-url');
      if (peekURL) return openIssuePeek(peekURL, rowPreview(row));
    } else if (e.key === 'Enter') {
      const link = row.querySelector<HTMLAnchorElement>('.list-item-large-title');
      if (link) {
        e.preventDefault();
        window.location.assign(link.href);
      }
    } else if (e.key === 'x') {
      const box = row.querySelector<HTMLInputElement>('.issue-checkbox');
      if (!box) return;
      e.preventDefault();
      box.checked = !box.checked;
      box.dispatchEvent(new Event('change', {bubbles: true}));
    } else if (e.key === 'y') {
      e.preventDefault();
      return copyBranchName(formatIssueBranchName(
        Number(row.getAttribute('data-issue-index') || '0'),
        row.querySelector('.list-item-large-title')?.textContent?.trim() || '',
        row.querySelector('.task-type-pill')?.textContent?.trim() || '',
      ));
    } else if (e.key === 'a' || e.key === 'd') {
      e.preventDefault();
      return assignOrClose(row, e.key === 'a', rows[focusedIdx + 1] ?? rows[focusedIdx - 1]);
    } else if (e.key === 'p') {
      const url = row.getAttribute('data-issue-priority-url');
      if (!url) return;
      e.preventDefault();
      const prev = Number(row.getAttribute('data-issue-priority') || '0');
      const next = (prev + 1) % 5;
      paintRowPriority(row, next, priorityLabel(next));
      row.classList.add('is-pending');
      const fd = new FormData();
      fd.set('priority', String(next));
      try {
        const resp = await POST(url, {data: fd});
        if (!resp.ok) throw new Error(`Failed (${resp.status})`);
        const data: unknown = await resp.json();
        if (!isPriorityResponse(data)) throw new Error('Failed to set priority');
        paintRowPriority(row, data.priority, data.priority_label);
        invalidatePeekCache(row.getAttribute('data-issue-peek-url') || '');
        showInfoToast(`#${row.getAttribute('data-issue-index')} priority: ${data.priority_label}`);
      } catch (err) {
        paintRowPriority(row, prev, priorityLabel(prev));
        showErrorToast(String(err));
      } finally {
        row.classList.remove('is-pending');
      }
    }
  });
}
