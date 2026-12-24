<script lang="ts" setup>
import {computed, nextTick, reactive, ref, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET, POST} from '../modules/fetch.ts';
import {editTargets, moveColumn, moveFocus, withColumns, type GridPos} from '../features/issue-table-grid.ts';

export type IssueTableColumn = {key: string, name: string, kind: string, options?: string[]};
export type IssueTableChoice = {value: string, name: string, color?: string, image?: string};
export type IssueTableRow = {id: number, index: number, url: string, cells: Record<string, string>, editUrl?: string};
export type IssueTableProps = {
  rows: IssueTableRow[] | null,
  columns: string[],
  available: IssueTableColumn[],
  choices: Record<string, IssueTableChoice[]>,
  choicesPerRepo?: boolean,
  locale: Record<string, string>,
};
type EditResult = {index: number, conflict?: boolean, error?: string, cells?: Record<string, string>};

const props = defineProps<{data: IssueTableProps}>();
const t = (key: string) => props.data.locale[key] ?? key;

const rows = reactive<IssueTableRow[]>(props.data.rows ?? []);
const columns = ref<string[]>(props.data.columns);
const byKey = new Map(props.data.available.map((c) => [c.key, c]));
const shown = computed(() => columns.value.flatMap((k) => byKey.get(k) ?? []));
const selected = reactive(new Set<number>());
const focus = ref<GridPos>({row: 0, col: 1});
const editing = shallowRef<GridPos | null>(null);
const draftText = ref('');
const draftList = ref<string[]>([]);
const busy = ref(false);
const status = ref('');
const cellErrors = reactive(new Map<string, string>());
// what a repository's issues can be set to, by the row's editUrl
const repoChoices = shallowRef(new Map<string, Record<string, IssueTableChoice[]>>());

const multiKinds = new Set(['labels', 'users']);
const toggleKinds = new Set(['checkbox']);
const repoKinds = new Set(['labels', 'users', 'milestone']);

function choicesFor(col: IssueTableColumn, row: IssueTableRow): IssueTableChoice[] {
  if (col.kind === 'select') return [{value: '', name: t('none')}, ...(col.options ?? []).map((o) => ({value: o, name: o}))];
  return repoChoices.value.get(row.editUrl ?? '')?.[col.key] ?? props.data.choices[col.key] ?? [];
}

async function loadRepoChoices(editUrl: string) {
  if (repoChoices.value.has(editUrl)) return;
  const resp = await GET(editUrl);
  if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
  repoChoices.value = new Map(repoChoices.value).set(editUrl, await resp.json());
}

// a value can be set without being offered any more, like an archived label
function choiceOf(col: IssueTableColumn, row: IssueTableRow, value: string): IssueTableChoice | undefined {
  const matches = (c: IssueTableChoice) => c.value === value;
  return choicesFor(col, row).find(matches) ?? props.data.choices[col.key]?.find(matches);
}

function choiceName(col: IssueTableColumn, row: IssueTableRow, value: string): string {
  return choiceOf(col, row, value)?.name ?? value;
}

function listValue(value: string): string[] {
  return value ? value.split(',') : [];
}

function cellId(r: number, c: number) {
  return `issue-table-cell-${r}-${c}`;
}

function focusCell(pos: GridPos) {
  focus.value = pos;
  nextTick(() => document.querySelector<HTMLElement>(`#${cellId(pos.row, pos.col)}`)?.focus());
}

function canEdit(row: IssueTableRow, col: IssueTableColumn): boolean {
  return Boolean(row.editUrl) && col.kind !== 'repo';
}

async function startEdit(pos: GridPos) {
  const col = shown.value[pos.col - 1];
  const row = rows[pos.row];
  if (!col || busy.value || !canEdit(row, col)) return;
  if (props.data.choicesPerRepo && repoKinds.has(col.kind)) {
    busy.value = true;
    try {
      await loadRepoChoices(row.editUrl!);
    } catch (err) {
      status.value = String(err);
      return;
    } finally {
      busy.value = false;
    }
    if (focus.value.row !== pos.row || focus.value.col !== pos.col) return; // moved on while it loaded
  }
  const value = row.cells[col.key];
  if (toggleKinds.has(col.kind)) {
    commit(pos, value ? 'false' : 'true');
    return;
  }
  draftText.value = value;
  draftList.value = listValue(value);
  editing.value = pos;
  nextTick(() => document.querySelector<HTMLElement>(`#${cellId(pos.row, pos.col)} [data-editor-focus]`)?.focus());
}

// a touch screen has no double click
function onCellClick(e: MouseEvent, pos: GridPos) {
  if (!(e instanceof PointerEvent) || e.pointerType !== 'touch' || isEditing(pos)) return;
  if (e.target instanceof Element && e.target.closest('a')) return;
  focus.value = pos;
  startEdit(pos);
}

function cancelEdit() {
  const pos = editing.value;
  editing.value = null;
  if (pos) focusCell(pos);
}

async function postEdit(url: string, data: Record<string, unknown>): Promise<EditResult[]> {
  const resp = await POST(url, {data});
  const isJson = resp.headers.get('content-type')?.includes('application/json');
  if (!resp.ok) throw new Error((isJson && (await resp.json()).errorMessage) || `HTTP ${resp.status}`);
  return (await resp.json()).results;
}

async function commit(pos: GridPos, value: string) {
  const col = shown.value[pos.col - 1];
  const row = rows[pos.row];
  editing.value = null;
  if (value === row.cells[col.key]) {
    focusCell(pos);
    return;
  }
  const targets = new Set(editTargets(row.id, selected));
  const byUrl = Map.groupBy(rows.filter((r) => r.editUrl && targets.has(r.id)), (r) => r.editUrl!);
  busy.value = true;
  try {
    let problem = '';
    for (const [url, group] of byUrl) {
      const sent = group.map((r) => ({index: r.index, expected: r.cells[col.key]}));
      let results: EditResult[];
      try {
        results = await postEdit(url, {column: col.key, value, rows: sent});
      } catch (err) {
        // the other repositories still get their edit
        results = sent.map(({index}) => ({index, error: String(err)}));
      }
      for (const res of results) {
        const target = group.find((r) => r.index === res.index)!;
        if (res.cells) target.cells = {...target.cells, ...res.cells};
        const error = res.conflict ? t('conflict') : res.error;
        if (error) cellErrors.set(`${target.id}:${col.key}`, error);
        else cellErrors.delete(`${target.id}:${col.key}`);
        problem ||= error ?? '';
      }
    }
    status.value = problem || t('saved');
  } finally {
    busy.value = false;
    focusCell(pos);
  }
}

function isEditing(pos: GridPos) {
  return editing.value?.row === pos.row && editing.value.col === pos.col;
}

// editors save on Enter or when focus leaves them, so moving through a closed select never saves early
function commitDraft(pos: GridPos) {
  if (!isEditing(pos)) return;
  const col = shown.value[pos.col - 1];
  commit(pos, multiKinds.has(col.kind) ? [...draftList.value].sort().join(',') : draftText.value);
}

function onEditorFocusout(e: FocusEvent, pos: GridPos) {
  if (e.currentTarget instanceof HTMLElement && e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget)) return;
  commitDraft(pos);
}

function toggleRow(id: number) {
  if (selected.has(id)) selected.delete(id);
  else selected.add(id);
}

const allSelected = computed(() => rows.length > 0 && selected.size === rows.length);
function toggleAll() {
  if (allSelected.value) selected.clear();
  else for (const r of rows) selected.add(r.id);
}

function onGridKeydown(e: KeyboardEvent, pos: GridPos) {
  if (editing.value) return;
  const next = moveFocus(pos, e.key, rows.length, shown.value.length + 1, e.ctrlKey || e.metaKey);
  if (next) {
    e.preventDefault();
    e.stopPropagation();
    focusCell(next);
    return;
  }
  if (e.key === ' ' && pos.col === 0) {
    e.preventDefault();
    toggleRow(rows[pos.row].id);
  } else if ((e.key === 'Enter' || e.key === 'F2' || e.key === ' ') && pos.col > 0) {
    e.preventDefault();
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) window.location.assign(rows[pos.row].url);
    else startEdit(pos);
  } else if (e.key === 'x') {
    e.preventDefault();
    toggleRow(rows[pos.row].id);
  } else {
    return;
  }
  e.stopPropagation();
}

function onEditorKeydown(e: KeyboardEvent, pos: GridPos) {
  e.stopPropagation();
  if (e.key === 'Escape') {
    e.preventDefault();
    cancelEdit();
  } else if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault();
    commitDraft(pos);
  }
}

function setColumns(next: string[]) {
  columns.value = next;
  const query = withColumns(window.location.search, next);
  window.history.replaceState(null, '', `?${query}`);
  for (const input of document.querySelectorAll<HTMLInputElement>('.js-saved-view-query')) input.value = query;
  for (const input of document.querySelectorAll<HTMLInputElement>('form[method="get"] input[name="columns"]')) input.value = next.join(',');
  for (const link of document.querySelectorAll<HTMLAnchorElement>('.pagination a[href], a[href*="layout=table"]')) {
    const url = new URL(link.href);
    if (url.pathname !== window.location.pathname) continue;
    url.searchParams.set('columns', next.join(','));
    link.href = url.href;
  }
}

function toggleColumn(key: string) {
  setColumns(columns.value.includes(key) ? columns.value.filter((k) => k !== key) : [...columns.value, key]);
}

function inputType(kind: string) {
  return kind === 'number' ? 'number' : kind === 'date' ? 'date' : 'text';
}
</script>

<template>
  <div class="issue-table" :aria-busy="busy">
    <div class="issue-table-toolbar flex-text-block tw-flex-wrap">
      <details class="issue-table-columns">
        <summary class="ui mini basic button"><SvgIcon name="octicon-columns" :size="14"/> {{ t('columns') }}</summary>
        <ul class="issue-table-column-list">
          <li v-for="col in data.available" :key="col.key" class="flex-text-block">
            <label class="flex-text-inline tw-flex-1">
              <input type="checkbox" :checked="columns.includes(col.key)" :disabled="col.key === 'title'" @change="toggleColumn(col.key)">
              {{ col.name }}
            </label>
            <template v-if="columns.includes(col.key) && col.key !== 'title'">
              <button type="button" class="btn interact-fg" :aria-label="`${t('move_up')}: ${col.name}`" @click="setColumns(moveColumn(columns, col.key, -1))">↑</button>
              <button type="button" class="btn interact-fg" :aria-label="`${t('move_down')}: ${col.name}`" @click="setColumns(moveColumn(columns, col.key, 1))">↓</button>
            </template>
          </li>
        </ul>
      </details>
      <span v-if="selected.size" class="tw-text-12">{{ selected.size }} {{ t('selected') }} · {{ t('edit_selected') }}</span>
      <span class="tw-text-12 tw-text-text-light issue-table-help">{{ t('help') }}</span>
    </div>
    <p class="tw-sr-only" role="status" aria-live="polite">{{ status }}</p>
    <div class="issue-table-scroll">
      <table class="issue-table-grid" role="grid" :aria-rowcount="rows.length + 1" :aria-colcount="shown.length + 1">
        <thead>
          <tr>
            <th scope="col" class="issue-table-select">
              <input type="checkbox" :checked="allSelected" :aria-label="t('select_all')" @change="toggleAll">
            </th>
            <th v-for="col in shown" :key="col.key" scope="col">{{ col.name }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(row, r) in rows" :key="row.id" :class="{'is-selected': selected.has(row.id)}" :aria-selected="selected.has(row.id)">
            <td
              :id="cellId(r, 0)" class="issue-table-select" role="gridcell"
              :tabindex="focus.row === r && focus.col === 0 ? 0 : -1"
              @keydown="onGridKeydown($event, {row: r, col: 0})" @focus="focus = {row: r, col: 0}"
            >
              <input type="checkbox" tabindex="-1" :checked="selected.has(row.id)" :aria-label="`${t('select_row')} ${row.cells.repo ?? ''}#${row.index}`" @change="toggleRow(row.id)">
            </td>
            <td
              v-for="(col, ci) in shown" :id="cellId(r, ci + 1)" :key="col.key" role="gridcell"
              :data-label="col.name" :class="['issue-table-cell', `issue-table-kind-${col.kind}`, {'has-error': cellErrors.has(`${row.id}:${col.key}`)}]"
              :tabindex="focus.row === r && focus.col === ci + 1 ? 0 : -1"
              :aria-readonly="!canEdit(row, col)"
              @keydown="onGridKeydown($event, {row: r, col: ci + 1})" @focus="focus = {row: r, col: ci + 1}"
              @dblclick="startEdit({row: r, col: ci + 1})" @click="onCellClick($event, {row: r, col: ci + 1})"
            >
              <div
                v-if="isEditing({row: r, col: ci + 1})" class="issue-table-editor"
                @keydown="onEditorKeydown($event, {row: r, col: ci + 1})" @focusout="onEditorFocusout($event, {row: r, col: ci + 1})"
              >
                <fieldset v-if="multiKinds.has(col.kind)" class="issue-table-multi">
                  <legend class="tw-sr-only">{{ col.name }}</legend>
                  <label v-for="(c, i) in choicesFor(col, row)" :key="c.value" class="flex-text-inline">
                    <input v-model="draftList" type="checkbox" :value="c.value" :data-editor-focus="i === 0 ? '' : undefined"> {{ c.name }}
                  </label>
                </fieldset>
                <select v-else-if="choicesFor(col, row).length" v-model="draftText" data-editor-focus :aria-label="col.name">
                  <option v-for="c in choicesFor(col, row)" :key="c.value" :value="c.value">{{ c.name }}</option>
                </select>
                <input
                  v-else v-model="draftText" data-editor-focus :type="inputType(col.kind)" :aria-label="col.name"
                  :step="col.kind === 'number' ? 'any' : undefined" :maxlength="col.kind === 'text' ? 255 : undefined"
                >
              </div>
              <div v-else class="issue-table-value">
                <template v-if="col.key === 'title'">
                  <a :href="row.url" tabindex="-1">#{{ row.index }}</a> {{ row.cells.title }}
                </template>
                <template v-else-if="col.kind === 'state'">
                  <span class="flex-text-inline"><SvgIcon :name="row.cells.state === 'open' ? 'octicon-issue-opened' : 'octicon-issue-closed'" :class="row.cells.state === 'open' ? 'tw-text-green' : 'tw-text-red'"/> {{ choiceName(col, row, row.cells.state) }}</span>
                </template>
                <template v-else-if="col.kind === 'labels'">
                  <span v-for="id in listValue(row.cells.labels)" :key="id" class="ui label issue-table-label" :style="{'--label-color': choiceOf(col, row, id)?.color}">{{ choiceName(col, row, id) }}</span>
                </template>
                <template v-else-if="col.kind === 'users'">
                  <span v-for="name in listValue(row.cells.assignees)" :key="name" class="flex-text-inline tw-mr-2">
                    <img v-if="choiceOf(col, row, name)?.image" class="ui avatar" width="16" height="16" alt="" :src="choiceOf(col, row, name)!.image">{{ name }}
                  </span>
                </template>
                <template v-else-if="col.kind === 'checkbox'">
                  <SvgIcon v-if="row.cells[col.key]" name="octicon-check" :aria-label="col.name"/>
                </template>
                <template v-else-if="col.kind === 'priority' || col.kind === 'milestone'">
                  <span v-if="row.cells[col.key] !== '0'">{{ choiceName(col, row, row.cells[col.key]) }}</span>
                </template>
                <template v-else>{{ row.cells[col.key] }}</template>
                <span v-if="cellErrors.has(`${row.id}:${col.key}`)" class="issue-table-error" role="alert">{{ cellErrors.get(`${row.id}:${col.key}`) }}</span>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>
