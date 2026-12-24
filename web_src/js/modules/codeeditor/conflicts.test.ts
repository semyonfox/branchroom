import {importCodemirror} from './main.ts';
import {conflictEditing, parseConflictSegments} from './conflicts.ts';

const texts = {fromOurs: 'From feature', fromTheirs: 'From main', keepOurs: 'Keep feature', keepTheirs: 'Keep main', keepBoth: 'Keep both', keepSwapped: 'Keep both, main first', keepEdit: 'Keep my edit', number: 'Conflict %d', noLines: 'No lines'};

test('conflict choices, free edits and undo', async () => {
  const cm = await importCodemirror();
  const {doc, regions} = parseConflictSegments([
    {text: 'a\n'}, {conflict: true, ours: 'one\ntwo\n', theirs: 'three\n'}, {text: 'b\n'}, {conflict: true, theirs: 'four\n'},
  ], 1);
  const editing = conflictEditing(cm, regions, texts, () => {});
  const view = new cm.view.EditorView({doc, parent: document.body, extensions: [cm.commands.history(), editing.extension]});
  const click = (id: number, label: string) => {
    const buttons = view.dom.querySelectorAll<HTMLButtonElement>(`[data-conflict="${CSS.escape(String(id))}"] button`);
    [...buttons].find((button) => button.textContent === label)!.click();
  };
  const sides = () => editing.regions(view.state).map(({from, mid, to}) => [view.state.sliceDoc(from, mid), view.state.sliceDoc(mid, to)]);
  const start = [['one\ntwo\n', 'three\n'], ['', 'four\n']];
  expect(sides()).toEqual(start);

  click(1, 'Keep main');
  expect(view.state.sliceDoc()).toBe('a\nthree\nb\nfour\n');
  click(2, 'Keep feature');
  expect(view.state.sliceDoc()).toBe('a\nthree\nb\n');
  expect(sides()).toEqual([]);
  cm.commands.undo(view);
  expect(sides()).toEqual([['', 'four\n']]);
  cm.commands.redo(view);
  expect(sides()).toEqual([]);
  cm.commands.undo(view);
  cm.commands.undo(view);
  expect(view.state.sliceDoc()).toBe(doc);
  expect(sides()).toEqual(start);

  // joining the last line of one side with the first of the other keeps whole lines, and undo puts them back
  const {mid} = editing.regions(view.state)[0];
  view.dispatch({changes: {from: mid - 1, to: mid}, userEvent: 'delete'});
  expect(sides()[0]).toEqual(['one\n', 'twothree\n']);
  cm.commands.undo(view);
  expect(sides()).toEqual(start);

  // what is typed at the end of a side belongs to it
  view.dispatch({changes: {from: mid - 1, insert: '!\nmore'}, userEvent: 'input'});
  expect(sides()[0]).toEqual(['one\ntwo!\nmore\n', 'three\n']);
  click(1, 'Keep my edit');
  expect(view.state.sliceDoc()).toBe('a\none\ntwo!\nmore\nthree\nb\nfour\n');
  view.destroy();
});
