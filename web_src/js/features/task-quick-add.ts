import {POST} from '../modules/fetch.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';

export type ParsedQuickAdd = {
  title: string;
  priority: number;
  priorityLabel: string;
  dueDate: string;
  labels: string[];
  assignees: string[];
  parentIndex: number;
  issueType: string;
  recurRule: string;
};

const ISSUE_TYPES = new Set(['bug', 'feature', 'task', 'epic', 'chore']);
const RECUR_RULES = new Set(['daily', 'weekly', 'biweekly', 'monthly']);

const PRIORITY_TOKENS: Record<string, {level: number; label: string}> = {
  'p1': {level: 4, label: 'urgent'},
  '!urgent': {level: 4, label: 'urgent'},
  'p2': {level: 3, label: 'high'},
  '!high': {level: 3, label: 'high'},
  'p3': {level: 2, label: 'medium'},
  '!medium': {level: 2, label: 'medium'},
  'p4': {level: 1, label: 'low'},
  '!low': {level: 1, label: 'low'},
};

const WEEKDAYS: Record<string, number> = {
  sun: 0, mon: 1, tue: 2, wed: 3, thu: 4, fri: 5, sat: 6,
};

function formatYMD(d: Date): string {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

function parseDueToken(raw: string, now: Date): string {
  const val = raw.toLowerCase();
  const base = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  if (val === 'today') return formatYMD(base);
  if (val === 'tomorrow' || val === 'tmr') {
    base.setDate(base.getDate() + 1);
    return formatYMD(base);
  }
  if (val === 'nextweek') {
    base.setDate(base.getDate() + 7);
    return formatYMD(base);
  }
  if (val in WEEKDAYS) {
    const target = WEEKDAYS[val]!;
    let delta = (target - base.getDay() + 7) % 7;
    if (delta === 0) delta = 7;
    base.setDate(base.getDate() + delta);
    return formatYMD(base);
  }
  const relMatch = /^(\d+)d$/.exec(val);
  if (relMatch) {
    base.setDate(base.getDate() + Number(relMatch[1]));
    return formatYMD(base);
  }
  if (/^\d{4}-\d{2}-\d{2}$/.test(val)) return val;
  return '';
}

export function parseQuickAddInput(raw: string, now = new Date()): ParsedQuickAdd {
  const words = raw.trim().split(/\s+/).filter(Boolean);
  const titleParts: string[] = [];
  let priority = 0;
  let priorityLabel = '';
  let dueDate = '';
  const labels: string[] = [];
  const assignees: string[] = [];
  let parentIndex = 0;
  let issueType = '';
  let recurRule = '';

  for (const word of words) {
    const lower = word.toLowerCase();
    if (lower in PRIORITY_TOKENS) {
      priority = PRIORITY_TOKENS[lower]!.level;
      priorityLabel = PRIORITY_TOKENS[lower]!.label;
      continue;
    }
    if (lower.startsWith('type:')) {
      const t = lower.slice(5);
      if (ISSUE_TYPES.has(t)) {
        issueType = t;
        continue;
      }
    }
    if (lower.startsWith('every:')) {
      const r = lower.slice(6);
      if (RECUR_RULES.has(r)) {
        recurRule = r;
        continue;
      }
    }
    if (lower.startsWith('due:')) {
      const parsed = parseDueToken(word.slice(4), now);
      if (parsed) {
        dueDate = parsed;
        continue;
      }
    }
    if (word.startsWith('#') && word.length > 1 && !/^\d+$/.test(word.slice(1))) {
      const name = word.slice(1);
      if (!labels.includes(name)) labels.push(name);
      continue;
    }
    if (word.startsWith('@') && word.length > 1) {
      const user = word.slice(1);
      if (!assignees.includes(user)) assignees.push(user);
      continue;
    }
    const parentMatch = /^\^(\d+)$/.exec(word);
    if (parentMatch) {
      parentIndex = Number(parentMatch[1]);
      continue;
    }
    titleParts.push(word);
  }

  return {
    title: titleParts.join(' '),
    priority,
    priorityLabel,
    dueDate,
    labels,
    assignees,
    parentIndex,
    issueType,
    recurRule,
  };
}

let dialogEl: HTMLDialogElement | null = null;

function ensureQuickAddDialog(): HTMLDialogElement {
  if (dialogEl) return dialogEl;
  const dialog = document.createElement('dialog');
  dialog.id = 'task-quick-add-dialog';
  dialog.className = 'task-modal-dialog';
  dialog.innerHTML = `
    <form class="ui form task-quick-add-form" method="dialog">
      <div class="task-modal-header">
        <strong>Quick add issue</strong>
        <button type="button" class="btn task-modal-close" aria-label="Close">&times;</button>
      </div>
      <div class="field">
        <input type="text" class="js-quick-add-input" autocomplete="off" placeholder="Fix timeout p1 due:tomorrow @user #bug ^42" required>
      </div>
      <div class="task-quick-add-chips js-quick-add-chips"></div>
      <div class="field">
        <textarea rows="2" class="js-quick-add-body" placeholder="Optional description..."></textarea>
      </div>
      <div class="task-modal-footer">
        <span class="tw-text-text-light tw-text-12">Tokens: <code>p1</code>-<code>p4</code>, <code>due:tomorrow</code>, <code>@user</code>, <code>#label</code>, <code>^parent</code></span>
        <div class="flex-text-inline">
          <label class="flex-text-inline tw-text-12 tw-cursor-pointer">
            <input type="checkbox" class="js-quick-add-another"> Add another
          </label>
          <button type="submit" class="ui primary small button js-quick-add-submit">Create</button>
        </div>
      </div>
    </form>
  `;
  document.body.append(dialog);
  dialog.querySelector('.task-modal-close')!.addEventListener('click', () => dialog.close());
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) dialog.close();
  });
  dialogEl = dialog;
  return dialog;
}

function renderChips(container: HTMLElement, parsed: ParsedQuickAdd) {
  container.textContent = '';
  const addChip = (text: string, cls = '') => {
    const span = document.createElement('span');
    span.className = `task-chip ${cls}`.trim();
    span.textContent = text;
    container.append(span);
  };
  if (parsed.priority > 0) addChip(`priority: ${parsed.priorityLabel}`, `task-priority-${parsed.priority}`);
  if (parsed.issueType) addChip(`type: ${parsed.issueType}`);
  if (parsed.recurRule) addChip(`every: ${parsed.recurRule}`);
  if (parsed.dueDate) addChip(`due: ${parsed.dueDate}`);
  for (const label of parsed.labels) addChip(`#${label}`);
  for (const user of parsed.assignees) addChip(`@${user}`);
  if (parsed.parentIndex > 0) addChip(`parent: #${parsed.parentIndex}`);
}

export function openQuickAddDialog(opts: {url: string; projectId?: string; columnId?: string}) {
  const dialog = ensureQuickAddDialog();
  const form = dialog.querySelector<HTMLFormElement>('.task-quick-add-form')!;
  const input = dialog.querySelector<HTMLInputElement>('.js-quick-add-input')!;
  const body = dialog.querySelector<HTMLTextAreaElement>('.js-quick-add-body')!;
  const chips = dialog.querySelector<HTMLElement>('.js-quick-add-chips')!;
  const another = dialog.querySelector<HTMLInputElement>('.js-quick-add-another')!;
  const submitBtn = dialog.querySelector<HTMLButtonElement>('.js-quick-add-submit')!;

  input.value = '';
  body.value = '';
  chips.textContent = '';
  form.setAttribute('data-url', opts.url);
  form.setAttribute('data-project-id', opts.projectId || '');
  form.setAttribute('data-column-id', opts.columnId || '');

  input.oninput = () => renderChips(chips, parseQuickAddInput(input.value));
  input.onkeydown = (e) => {
    if (e.key === 'Enter' && e.shiftKey) {
      another.checked = true;
    }
  };

  form.onsubmit = async (e) => {
    e.preventDefault();
    const parsed = parseQuickAddInput(input.value);
    if (!parsed.title) {
      input.focus();
      return;
    }
    submitBtn.disabled = true;
    try {
      const fd = new FormData();
      fd.set('title', parsed.title);
      if (body.value.trim()) fd.set('body', body.value.trim());
      if (parsed.priority > 0) fd.set('priority', String(parsed.priority));
      if (parsed.dueDate) fd.set('due_date', parsed.dueDate);
      if (parsed.labels.length > 0) fd.set('labels', parsed.labels.join(','));
      if (parsed.assignees.length > 0) fd.set('assignees', parsed.assignees.join(','));
      if (parsed.parentIndex > 0) fd.set('parent_index', String(parsed.parentIndex));
      if (parsed.issueType) fd.set('issue_type', parsed.issueType);
      if (parsed.recurRule) fd.set('recur_rule', parsed.recurRule);
      const projectId = form.getAttribute('data-project-id');
      const columnId = form.getAttribute('data-column-id');
      if (projectId) fd.set('project_id', projectId);
      if (columnId) fd.set('column_id', columnId);

      const resp = await POST(form.getAttribute('data-url')!, {data: fd});
      if (!resp.ok) {
        const errData = await resp.json().catch(() => ({}));
        showErrorToast(errData.errorMessage || `Failed to create issue (${resp.status})`);
        return;
      }
      const created = await resp.json();
      showInfoToast(`Created #${created.index}: ${created.title}`);
      if (another.checked) {
        input.value = '';
        body.value = '';
        chips.textContent = '';
        input.focus();
      } else {
        dialog.close();
        window.location.reload();
      }
    } catch (err) {
      showErrorToast(String(err));
    } finally {
      submitBtn.disabled = false;
    }
  };

  dialog.showModal();
  input.focus();
}
