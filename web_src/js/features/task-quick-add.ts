import {POST} from '../modules/fetch.ts';
import {html} from '../utils/html.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';

export type QuickAddChip = {
  label: string;
  token: string;
  className: string;
};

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
  chips: QuickAddChip[];
};

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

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

const BARE_DUE = /^(?:today|tomorrow|tmr|nextweek|sun|mon|tue|wed|thu|fri|sat|\d+d)$/;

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
    const target = WEEKDAYS[val];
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

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function removeQuickAddToken(raw: string, token: string): string {
  const parts = token.trim().split(/\s+/).map(escapeRegExp);
  const pattern = new RegExp(`(^|\\s)${parts.join('\\s+')}(?=\\s|$)`, 'i');
  return raw.replace(pattern, '').replace(/[ \t]{2,}/g, ' ').trim();
}

export function parseQuickAddInput(raw: string, now = new Date()): ParsedQuickAdd {
  const words = raw.trim().split(/\s+/).filter(Boolean);
  const titleParts: string[] = [];
  const chips: QuickAddChip[] = [];
  let priority = 0;
  let priorityLabel = '';
  let dueDate = '';
  const labels: string[] = [];
  const assignees: string[] = [];
  let parentIndex = 0;
  let issueType = '';
  let recurRule = '';

  const pushDue = (token: string, parsedDue: string) => {
    dueDate = parsedDue;
    chips.push({label: `due: ${parsedDue}`, token, className: ''});
  };

  for (let i = 0; i < words.length; i++) {
    const word = words[i];
    const lower = word.toLowerCase();
    if (lower in PRIORITY_TOKENS) {
      priority = PRIORITY_TOKENS[lower].level;
      priorityLabel = PRIORITY_TOKENS[lower].label;
      chips.push({label: `priority: ${priorityLabel}`, token: word, className: `task-priority-${priority}`});
      continue;
    }
    if (lower.startsWith('type:')) {
      const t = lower.slice(5);
      if (ISSUE_TYPES.has(t)) {
        issueType = t;
        chips.push({label: `type: ${t}`, token: word, className: ''});
        continue;
      }
    }
    if (lower.startsWith('every:')) {
      const r = lower.slice(6);
      if (RECUR_RULES.has(r)) {
        recurRule = r;
        chips.push({label: `every: ${r}`, token: word, className: ''});
        continue;
      }
    }
    const nextWord = words[i + 1];
    if (lower === 'every' && nextWord && RECUR_RULES.has(nextWord.toLowerCase())) {
      const rule = nextWord.toLowerCase();
      recurRule = rule;
      chips.push({label: `every: ${rule}`, token: `${word} ${nextWord}`, className: ''});
      i++;
      continue;
    }
    if (lower.startsWith('due:')) {
      const parsedDue = parseDueToken(word.slice(4), now);
      if (parsedDue) {
        pushDue(word, parsedDue);
        continue;
      }
    }
    if (BARE_DUE.test(lower)) {
      const parsedDue = parseDueToken(word, now);
      if (parsedDue) {
        pushDue(word, parsedDue);
        continue;
      }
    }
    if (word.startsWith('#') && word.length > 1 && !/^\d+$/.test(word.slice(1))) {
      const name = word.slice(1);
      if (!labels.includes(name)) {
        labels.push(name);
        chips.push({label: `#${name}`, token: word, className: ''});
      }
      continue;
    }
    if (word.startsWith('@') && word.length > 1) {
      const user = word.slice(1);
      if (!assignees.includes(user)) {
        assignees.push(user);
        chips.push({label: `@${user}`, token: word, className: ''});
      }
      continue;
    }
    const parentMatch = /^\^(\d+)$/.exec(word);
    if (parentMatch) {
      parentIndex = Number(parentMatch[1]);
      chips.push({label: `parent: #${parentIndex}`, token: word, className: ''});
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
    chips,
  };
}

let dialogEl: HTMLDialogElement | null = null;
let openDialog = new AbortController();

function ensureQuickAddDialog(): HTMLDialogElement {
  if (dialogEl) return dialogEl;
  const dialog = document.createElement('dialog');
  dialog.id = 'task-quick-add-dialog';
  dialog.className = 'task-modal-dialog';
  dialog.setAttribute('aria-labelledby', 'task-quick-add-title');
  dialog.innerHTML = html`
    <form class="ui form task-quick-add-form" method="dialog">
      <div class="task-modal-header">
        <strong id="task-quick-add-title">Quick add issue</strong>
        <button type="button" class="btn task-modal-close" aria-label="Close">&times;</button>
      </div>
      <div class="field">
        <input type="text" class="js-quick-add-input" aria-label="Title" autocomplete="off" placeholder="Fix timeout p1 tomorrow @user #bug ^42" required>
      </div>
      <div class="task-quick-add-chips js-quick-add-chips"></div>
      <div class="field">
        <textarea rows="2" class="js-quick-add-body" aria-label="Description" placeholder="Optional description..."></textarea>
      </div>
      <div class="task-modal-footer">
        <span class="tw-text-text-light tw-text-12">Tokens: <code>p1</code>-<code>p4</code>, <code>today</code>, <code>every weekly</code>, <code>@user</code>, <code>#label</code>, <code>^parent</code>. Shift+Enter adds another.</span>
        <button type="submit" class="ui primary small button js-quick-add-submit">Create</button>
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

function renderChips(container: HTMLElement, input: HTMLInputElement) {
  const parsed = parseQuickAddInput(input.value);
  container.replaceChildren();
  for (const chip of parsed.chips) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = chip.className ? `task-chip ${chip.className}` : 'task-chip';
    btn.textContent = chip.label;
    btn.addEventListener('click', () => {
      input.value = removeQuickAddToken(input.value, chip.token);
      renderChips(container, input);
      input.focus();
    });
    container.append(btn);
  }
}

export function openQuickAddDialog(opts: {url: string; projectId?: string; columnId?: string}) {
  const dialog = ensureQuickAddDialog();
  const form = dialog.querySelector<HTMLFormElement>('.task-quick-add-form')!;
  const input = dialog.querySelector<HTMLInputElement>('.js-quick-add-input')!;
  const body = dialog.querySelector<HTMLTextAreaElement>('.js-quick-add-body')!;
  const chips = dialog.querySelector<HTMLElement>('.js-quick-add-chips')!;
  const submitBtn = dialog.querySelector<HTMLButtonElement>('.js-quick-add-submit')!;

  input.value = '';
  body.value = '';
  chips.replaceChildren();
  form.setAttribute('data-url', opts.url);
  form.setAttribute('data-project-id', opts.projectId || '');
  form.setAttribute('data-column-id', opts.columnId || '');

  let submitting = false;
  const submitQuickAdd = async (addAnother: boolean) => {
    if (submitting) return;
    const parsed = parseQuickAddInput(input.value);
    if (!parsed.title) {
      input.focus();
      return;
    }
    submitting = true;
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
        let errData: unknown = null;
        try {
          errData = await resp.json();
        } catch {} // a proxy's error page
        const message = isObject(errData) && typeof errData.errorMessage === 'string' ? errData.errorMessage : '';
        showErrorToast(message || `Failed to create issue (${resp.status})`);
        return;
      }
      const created: unknown = await resp.json();
      const createdIndex = isObject(created) && (typeof created.index === 'number' || typeof created.index === 'string') ? String(created.index) : '';
      const createdTitle = isObject(created) && typeof created.title === 'string' ? created.title : parsed.title;
      showInfoToast(`Created #${createdIndex}: ${createdTitle}`);
      if (addAnother) {
        input.value = '';
        body.value = '';
        chips.replaceChildren();
        input.focus();
      } else {
        dialog.close();
        window.location.reload();
      }
    } catch (err) {
      showErrorToast(String(err));
    } finally {
      submitting = false;
      submitBtn.disabled = false;
    }
  };

  // the dialog is reused, so drop the handlers of the last time it was open
  openDialog.abort();
  openDialog = new AbortController();
  const {signal} = openDialog;
  input.addEventListener('input', () => renderChips(chips, input), {signal});
  input.addEventListener('keydown', async (e) => {
    if (e.key !== 'Enter' || !e.shiftKey) return;
    e.preventDefault();
    await submitQuickAdd(true);
  }, {signal});
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    await submitQuickAdd(false);
  }, {signal});

  dialog.showModal();
  input.focus();
}
