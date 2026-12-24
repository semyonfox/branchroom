import {html} from '../utils/html.ts';
import {GET} from '../modules/fetch.ts';

const PRIORITY_LABELS = ['none', 'low', 'medium', 'high', 'urgent'];

export function priorityLabel(priority: number): string {
  return PRIORITY_LABELS[priority] ?? 'none';
}

export function priorityText(label: string): string {
  if (label === '' || label === 'none') return '';
  return label.charAt(0).toUpperCase() + label.slice(1);
}

export function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

export type PeekPreview = {index: string; title: string};

type PeekLabel = {name: string};
type PeekSub = {htmlURL: string; state: string; number: number; title: string};
type PeekParent = {number: number; title: string};
type PeekData = {
  index: number;
  title: string;
  state: string;
  url: string;
  priority: number;
  priorityLabel: string;
  dueDate: string;
  assignees: string[];
  labels: PeekLabel[];
  parent: PeekParent | null;
  agent: string;
  canWrite: boolean;
  bodyHTML: string;
  subIssues: PeekSub[];
  subCompleted: number;
};

function readStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.filter((item): item is string => typeof item === 'string');
}

function readLabels(value: unknown): PeekLabel[] {
  if (!Array.isArray(value)) return [];
  const labels: PeekLabel[] = [];
  for (const item of value) {
    if (!isObject(item) || typeof item.name !== 'string' || item.name === '') continue;
    labels.push({name: item.name});
  }
  return labels;
}

function readSubs(value: unknown): PeekSub[] {
  if (!Array.isArray(value)) return [];
  const subs: PeekSub[] = [];
  for (const item of value) {
    if (!isObject(item) || typeof item.html_url !== 'string' || typeof item.title !== 'string') continue;
    subs.push({
      htmlURL: item.html_url,
      state: typeof item.state === 'string' ? item.state : '',
      number: typeof item.number === 'number' ? item.number : 0,
      title: item.title,
    });
  }
  return subs;
}

function readParent(value: unknown): PeekParent | null {
  if (!isObject(value) || typeof value.number !== 'number' || typeof value.title !== 'string') return null;
  return {number: value.number, title: value.title};
}

function readAgent(value: unknown): string {
  if (!isObject(value) || typeof value.agent !== 'string') return '';
  return value.agent;
}

function readPeek(value: unknown): PeekData | null {
  if (!isObject(value)) return null;
  if (typeof value.index !== 'number' || typeof value.title !== 'string' || typeof value.url !== 'string') return null;
  const priority = typeof value.priority === 'number' ? value.priority : 0;
  return {
    index: value.index,
    title: value.title,
    state: typeof value.state === 'string' ? value.state : '',
    url: value.url,
    priority,
    priorityLabel: typeof value.priority_label === 'string' ? value.priority_label : priorityLabel(priority),
    dueDate: typeof value.due_date === 'string' ? value.due_date : '',
    assignees: readStringList(value.assignees),
    labels: readLabels(value.labels),
    parent: readParent(value.parent),
    agent: readAgent(value.agent),
    canWrite: value.can_write === true,
    bodyHTML: typeof value.body_html === 'string' ? value.body_html : '',
    subIssues: readSubs(value.sub_issues),
    subCompleted: typeof value.sub_completed === 'number' ? value.sub_completed : 0,
  };
}

let peekDialog: HTMLDialogElement | null = null;
let peekGeneration = 0;

const peekCache = new Map<string, {ts: number; data: PeekData}>();
const PEEK_CACHE_TTL_MS = 10_000;

export function peekDialogOpen(): boolean {
  const peek = document.querySelector('#task-peek-dialog');
  return peek instanceof HTMLDialogElement && peek.open;
}

export function invalidatePeekCache(peekURL: string) {
  if (peekURL) peekCache.delete(peekURL);
}

function ensurePeekDialog(): HTMLDialogElement {
  if (peekDialog) return peekDialog;
  const dialog = document.createElement('dialog');
  dialog.id = 'task-peek-dialog';
  dialog.className = 'task-modal-dialog task-peek-dialog';
  dialog.setAttribute('aria-labelledby', 'task-peek-title');
  dialog.innerHTML = html`
    <div class="task-modal-header">
      <div class="flex-text-inline tw-min-w-0">
        <strong id="task-peek-title" class="js-peek-title gt-ellipsis"></strong>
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

function previewTitle(preview: PeekPreview): string {
  return preview.index ? `#${preview.index} ${preview.title}` : preview.title;
}

function appendPriorityControl(metaEl: HTMLElement, data: PeekData, peekURL: string) {
  if (data.canWrite) {
    const select = document.createElement('select');
    select.className = 'task-inline-select js-task-priority-select';
    select.setAttribute('data-priority', String(data.priority));
    select.setAttribute('data-url', peekURL.replace(/\/peek$/, '/priority'));
    select.setAttribute('aria-label', `Priority #${data.index}`);
    const options: Array<[string, string]> = [
      ['0', 'No priority'],
      ['1', 'Low'],
      ['2', 'Medium'],
      ['3', 'High'],
      ['4', 'Urgent'],
    ];
    for (const [value, label] of options) {
      const option = document.createElement('option');
      option.value = value;
      option.textContent = label;
      option.selected = Number(value) === data.priority;
      select.append(option);
    }
    metaEl.append(select);
    return;
  }
  const text = priorityText(data.priorityLabel);
  if (data.priority <= 0 || text === '') return;
  const badge = document.createElement('span');
  badge.className = `task-priority-badge task-priority-${data.priority}`;
  badge.textContent = text;
  metaEl.append(badge);
}

function renderPeek(data: PeekData, peekURL: string) {
  const dialog = ensurePeekDialog();
  const titleEl = dialog.querySelector<HTMLElement>('.js-peek-title')!;
  const stateEl = dialog.querySelector<HTMLElement>('.js-peek-state')!;
  const openLink = dialog.querySelector<HTMLAnchorElement>('.js-peek-open')!;
  const metaEl = dialog.querySelector<HTMLElement>('.js-peek-meta')!;
  const bodyEl = dialog.querySelector<HTMLElement>('.js-peek-body')!;
  const subsEl = dialog.querySelector<HTMLElement>('.js-peek-subs')!;

  titleEl.textContent = `#${data.index} ${data.title}`;
  stateEl.textContent = data.state;
  openLink.href = data.url;

  metaEl.textContent = '';
  appendPriorityControl(metaEl, data, peekURL);
  for (const label of data.labels) {
    const chip = document.createElement('span');
    chip.className = 'task-chip';
    chip.textContent = label.name;
    metaEl.append(chip);
  }
  if (data.agent) {
    const badge = document.createElement('span');
    badge.className = 'forge-agent-tag';
    badge.textContent = data.agent;
    metaEl.append(badge);
  }
  if (data.dueDate) {
    const due = document.createElement('span');
    due.textContent = `Due: ${data.dueDate}`;
    metaEl.append(due);
  }
  if (data.assignees.length > 0) {
    const assignees = document.createElement('span');
    assignees.textContent = `Assignees: ${data.assignees.join(', ')}`;
    metaEl.append(assignees);
  }
  if (data.parent) {
    const parent = document.createElement('span');
    parent.textContent = `Parent: #${data.parent.number} ${data.parent.title}`;
    metaEl.append(parent);
  }
  if (metaEl.childElementCount === 0) metaEl.textContent = 'No metadata set.';

  bodyEl.innerHTML = data.bodyHTML || html`<p class="tw-text-text-light">No description.</p>`;
  subsEl.textContent = '';
  if (data.subIssues.length > 0) {
    const heading = document.createElement('div');
    heading.className = 'tw-font-semibold tw-mb-2';
    heading.textContent = `Sub-issues (${data.subCompleted}/${data.subIssues.length})`;
    subsEl.append(heading);
    const ul = document.createElement('ul');
    ul.className = 'task-sub-list';
    for (const sub of data.subIssues) {
      const li = document.createElement('li');
      li.className = 'task-sub-row';
      const a = document.createElement('a');
      a.href = sub.htmlURL;
      a.className = 'muted';
      a.textContent = `[${sub.state}] #${sub.number} ${sub.title}`;
      li.append(a);
      ul.append(li);
    }
    subsEl.append(ul);
  }
}

export async function openIssuePeek(peekURL: string, preview?: PeekPreview) {
  const generation = ++peekGeneration;
  const dialog = ensurePeekDialog();
  const titleEl = dialog.querySelector<HTMLElement>('.js-peek-title')!;
  const bodyEl = dialog.querySelector<HTMLElement>('.js-peek-body')!;
  const metaEl = dialog.querySelector<HTMLElement>('.js-peek-meta')!;
  const subsEl = dialog.querySelector<HTMLElement>('.js-peek-subs')!;
  const stateEl = dialog.querySelector<HTMLElement>('.js-peek-state')!;

  if (preview) titleEl.textContent = previewTitle(preview);

  const cached = peekCache.get(peekURL);
  if (cached && Date.now() - cached.ts < PEEK_CACHE_TTL_MS) {
    renderPeek(cached.data, peekURL);
    if (!dialog.open) dialog.showModal();
    return;
  }

  if (!preview) titleEl.textContent = 'Loading...';
  stateEl.textContent = '';
  bodyEl.textContent = '';
  metaEl.textContent = '';
  subsEl.textContent = '';
  if (!dialog.open) dialog.showModal();

  try {
    const resp = await GET(peekURL);
    if (generation !== peekGeneration) return;
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    const data = readPeek(await resp.json());
    if (generation !== peekGeneration) return;
    if (!data) throw new Error('Unable to load issue');
    peekCache.set(peekURL, {ts: Date.now(), data});
    renderPeek(data, peekURL);
  } catch (err) {
    if (generation !== peekGeneration) return;
    titleEl.textContent = 'Unable to load issue';
    bodyEl.textContent = String(err);
  }
}
