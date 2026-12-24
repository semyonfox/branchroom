import {registerGlobalInitFunc} from '../modules/observer.ts';
import {buildLanguageDescriptions, importCodemirror} from '../modules/codeeditor/main.ts';
import {conflictEditing, parseConflictSegments} from '../modules/codeeditor/conflicts.ts';
import {POST} from '../modules/fetch.ts';
import {handleFetchActionSuccessJson} from '../modules/fetch-action.ts';
import {errorMessage} from '../modules/errors.ts';
import {hideElem, showElem} from '../utils/dom.ts';
import type {ConflictEditing, ConflictSegment, ConflictTexts} from '../modules/codeeditor/conflicts.ts';
import type {EditorView} from '@codemirror/view';

type ConflictFile = {
  path: string,
  segments: ConflictSegment[],
  config: {filename: string, indentStyle: string, indentSize: number, tabWidth: number},
};
type FileEditor = {path: string, view: EditorView, editing: ConflictEditing, elLeft: HTMLElement, btnUndo: HTMLButtonElement};

async function initPullConflicts(el: HTMLElement) {
  const text = (name: string) => el.getAttribute(`data-text-${name}`)!;
  const textLeft = (count: number) => text(count === 0 ? 'left-0' : count === 1 ? 'left-1' : 'left-n').replace('%d', () => String(count));
  const texts: ConflictTexts = {
    fromOurs: text('from-ours'), fromTheirs: text('from-theirs'),
    keepOurs: text('keep-ours'), keepTheirs: text('keep-theirs'), keepBoth: text('keep-both'), keepSwapped: text('keep-both-swapped'), keepEdit: text('keep-edit'),
    number: text('number'), noLines: text('no-lines'),
  };
  const elLeft = el.querySelector<HTMLElement>('.forge-conflicts-left')!;
  const elError = el.querySelector<HTMLElement>('.forge-conflicts-error')!;
  const btnNext = el.querySelector<HTMLButtonElement>('.forge-conflicts-next')!;
  const btnCommit = el.querySelector<HTMLButtonElement>('.forge-conflicts-commit')!;
  const files: ConflictFile[] = JSON.parse(el.getAttribute('data-files')!);
  const cm = await importCodemirror();
  const languages = buildLanguageDescriptions(cm);
  const editors: FileEditor[] = [];
  let dirty = false, committing = false;

  const openConflicts = () => editors.flatMap((editor) => editor.editing.regions(editor.view.state).map(({id}) => ({editor, id})));

  const refresh = () => {
    const open = openConflicts();
    const status = textLeft(open.length);
    if (elLeft.textContent !== status) elLeft.textContent = status;
    btnNext.disabled = !open.length;
    btnCommit.disabled = Boolean(open.length) || committing;
    for (const editor of editors) {
      editor.elLeft.textContent = textLeft(editor.editing.regions(editor.view.state).length);
      editor.btnUndo.disabled = !cm.commands.undoDepth(editor.view.state);
    }
  };

  // conflicts are numbered through all files, so the next one is the first open one with a higher number
  let lastID = 0;
  const focusNext = (afterID: number) => {
    const open = openConflicts();
    const next = open.find(({id}) => id > afterID) ?? open[0];
    if (!next) {
      btnCommit.focus();
      return;
    }
    lastID = next.id;
    next.editor.editing.focus(next.editor.view, next.id);
  };

  const showError = (message: string, isHtml: boolean) => {
    if (isHtml) elError.innerHTML = message; // rendered by the backend
    else elError.textContent = message;
    showElem(elError);
  };

  const commit = async () => {
    committing = true;
    btnCommit.classList.add('is-loading');
    hideElem(elError);
    refresh();
    try {
      const resp = await POST(el.getAttribute('data-url')!, {
        headers: {'X-Gitea-Fetch-Action': '1'},
        data: {
          headCommitID: el.getAttribute('data-head-commit-id'),
          baseCommitID: el.getAttribute('data-base-commit-id'),
          files: editors.map(({path, view}) => ({path, content: view.state.sliceDoc()})),
        },
      });
      const isJson = resp.headers.get('content-type')?.includes('application/json');
      const data = isJson ? await resp.json() : null;
      if (resp.ok && data) {
        dirty = false;
        handleFetchActionSuccessJson(el, data);
        return;
      }
      showError(data?.errorMessage ?? `${resp.status} ${resp.statusText}`, data?.renderFormat === 'html');
    } catch (err) {
      showError(errorMessage(err), false);
    }
    committing = false;
    btnCommit.classList.remove('is-loading');
    refresh();
  };

  let nextID = 1;
  for (const [index, elFile] of el.querySelectorAll<HTMLElement>('.forge-conflicts-file').entries()) {
    const file = files[index];
    const {doc, regions} = parseConflictSegments(file.segments, nextID);
    nextID += regions.length;
    const editing = conflictEditing(cm, regions, texts, (id) => focusNext(id));
    const matched = cm.language.LanguageDescription.matchFilename(languages, file.config.filename);
    const language = matched ? await matched.load() : [];
    const container = elFile.querySelector<HTMLElement>('.forge-conflicts-editor')!;
    container.setAttribute('data-language', matched?.name.toLowerCase() ?? '');
    container.replaceChildren();
    const {indentStyle, indentSize, tabWidth} = file.config;
    const view = new cm.view.EditorView({
      doc,
      parent: container,
      extensions: [
        cm.view.lineNumbers(),
        cm.view.highlightSpecialChars(),
        cm.view.drawSelection(),
        cm.view.EditorView.lineWrapping,
        cm.view.EditorView.contentAttributes.of({'aria-label': file.path}),
        cm.language.syntaxHighlighting(cm.highlight.classHighlighter),
        cm.language.indentUnit.of(indentStyle === 'tab' ? '\t' : ' '.repeat(indentSize || 4)),
        cm.state.EditorState.tabSize.of(tabWidth || 4),
        cm.commands.history(),
        cm.view.keymap.of([...cm.commands.defaultKeymap, ...cm.commands.historyKeymap]), // Tab stays free to reach the buttons
        language,
        editing.extension,
        cm.view.EditorView.updateListener.of((update) => {
          if (update.docChanged || editing.regions(update.startState) !== editing.regions(update.state)) {
            dirty = true;
            refresh();
          }
        }),
      ],
    });
    const btnUndo = elFile.querySelector<HTMLButtonElement>('.forge-conflicts-undo')!;
    btnUndo.addEventListener('click', () => {
      cm.commands.undo(view);
      if (btnUndo.disabled) view.focus();
    });
    editors.push({path: file.path, view, editing, elLeft: elFile.querySelector<HTMLElement>('.forge-conflicts-file-left')!, btnUndo});
  }

  btnNext.addEventListener('click', () => focusNext(lastID));
  btnCommit.addEventListener('click', commit);
  window.addEventListener('beforeunload', (e) => {
    if (dirty) e.preventDefault();
  });
  refresh();
}

export function initRepoPullConflicts() {
  registerGlobalInitFunc('initRepoPullConflicts', initPullConflicts);
}
