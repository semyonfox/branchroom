import type {ChangeDesc, EditorState, StateEffect, StateField, Text, Extension} from '@codemirror/state';
import type {DecorationSet, EditorView} from '@codemirror/view';
import type {CodemirrorModules} from './main.ts';

export type ConflictSegment = {text?: string, conflict?: boolean, ours?: string, theirs?: string};
export type ConflictChoice = 'ours' | 'theirs' | 'both' | 'swapped';

// the lines of our side are [from, mid), the ones of the other side are [mid, to). The document has no marker lines
export type ConflictRegion = {id: number, from: number, mid: number, to: number, edited: boolean};

export type ConflictTexts = {
  fromOurs: string, fromTheirs: string,
  keepOurs: string, keepTheirs: string, keepBoth: string, keepSwapped: string, keepEdit: string,
  number: string, // with %d
  noLines: string,
};

export function parseConflictSegments(segments: ConflictSegment[], firstID: number): {doc: string, regions: ConflictRegion[]} {
  let doc = '';
  const regions: ConflictRegion[] = [];
  for (const segment of segments) {
    if (!segment.conflict) {
      doc += segment.text ?? '';
      continue;
    }
    const from = doc.length;
    const mid = from + (segment.ours ?? '').length;
    doc += (segment.ours ?? '') + (segment.theirs ?? '');
    regions.push({id: firstID + regions.length, from, mid, to: doc.length, edited: false});
  }
  return {doc, regions};
}

// joining lines can move a boundary into the middle of a line, a side always has whole lines
function mapRegion(region: ConflictRegion, changes: ChangeDesc, doc: Text): ConflictRegion {
  const lineStart = (pos: number) => doc.lineAt(changes.mapPos(pos, -1)).from;
  const mappedFrom = changes.mapPos(region.from, -1);
  const fromLine = doc.lineAt(mappedFrom);
  const from = fromLine.from === mappedFrom ? mappedFrom : Math.min(fromLine.to + 1, doc.length);
  const mid = Math.max(from, lineStart(region.mid));
  const to = Math.max(mid, lineStart(region.to));
  const edited = region.edited || changes.touchesRange(region.from, Math.max(region.from, region.to - 1)) !== false;
  return {id: region.id, from, mid, to, edited};
}

export type ConflictEditing = {
  extension: Extension;
  regions: (state: EditorState) => readonly ConflictRegion[];
  focus: (view: EditorView, id: number) => void;
};

export function conflictEditing(cm: CodemirrorModules, initial: ConflictRegion[], texts: ConflictTexts, onResolved: (id: number) => void): ConflictEditing {
  const {Decoration, EditorView, WidgetType} = cm.view;
  const {StateEffect, StateField} = cm.state;

  const setRegions = StateEffect.define<readonly ConflictRegion[]>();

  const field: StateField<readonly ConflictRegion[]> = StateField.define({
    create: () => initial as readonly ConflictRegion[],
    update(regions, tr) {
      const effects = tr.effects.filter((effect): effect is StateEffect<readonly ConflictRegion[]> => effect.is(setRegions));
      if (effects.length) return effects.at(-1)!.value; // undoing several steps at once ends with the oldest one
      if (!tr.docChanged || !regions.length) return regions;
      return regions.map((region) => mapRegion(region, tr.changes, tr.state.doc));
    },
  });

  // positions can't tell where a side was before its lines were joined or removed, so undo restores all of them
  const undoRegions = cm.commands.invertedEffects.of((tr) => {
    const before = tr.startState.field(field);
    return before === tr.state.field(field) ? [] : [setRegions.of(before)];
  });

  const resolve = (view: EditorView, id: number, choice: ConflictChoice) => {
    const regions = view.state.field(field);
    const region = regions.find((item) => item.id === id);
    if (!region) return;
    const {from, mid, to} = region;
    let changes = view.state.changes();
    if (choice === 'ours') changes = view.state.changes({from: mid, to});
    else if (choice === 'theirs') changes = view.state.changes({from, to: mid});
    else if (choice === 'swapped') {
      const [ours, theirs] = [view.state.sliceDoc(from, mid), view.state.sliceDoc(mid, to)];
      const swapped = theirs.endsWith('\n') ? theirs + ours : `${theirs}\n${ours.replace(/\n$/, '')}`; // the file's last line may have no newline
      changes = view.state.changes({from, to, insert: swapped});
    }
    const doc = changes.apply(view.state.doc);
    const rest = regions.filter((item) => item.id !== id).map((item) => ({...mapRegion(item, changes, doc), edited: item.edited}));
    view.dispatch({
      changes,
      effects: setRegions.of(rest),
      annotations: cm.commands.isolateHistory.of('full'),
      selection: {anchor: changes.mapPos(from, -1)},
      userEvent: 'input.resolve',
    });
    onResolved(id);
  };

  class SideWidget extends WidgetType {
    id: number;
    side: 'ours' | 'theirs';
    empty: boolean;
    otherEmpty: boolean;
    edited: boolean;

    constructor(region: ConflictRegion, side: 'ours' | 'theirs') {
      super();
      this.id = region.id;
      this.side = side;
      this.empty = side === 'ours' ? region.from === region.mid : region.mid === region.to;
      this.otherEmpty = side === 'ours' ? region.mid === region.to : region.from === region.mid;
      this.edited = region.edited;
    }

    override eq(other: SideWidget) {
      return this.id === other.id && this.side === other.side && this.empty === other.empty && this.otherEmpty === other.otherEmpty && this.edited === other.edited;
    }

    override toDOM(view: EditorView) {
      const number = texts.number.replace('%d', () => String(this.id));
      const el = document.createElement('div');
      el.className = `cm-conflict-side cm-conflict-${this.side}`;
      el.setAttribute('data-conflict', String(this.id));
      const name = document.createElement('strong');
      name.textContent = this.side === 'ours' ? `${number}: ${texts.fromOurs}` : texts.fromTheirs;
      el.append(name);
      if (this.empty) {
        const note = document.createElement('span');
        note.textContent = texts.noLines;
        el.append(note);
      }
      if (this.side === 'theirs') return el;

      const buttons = document.createElement('div');
      buttons.className = 'cm-conflict-buttons';
      buttons.setAttribute('role', 'group');
      buttons.setAttribute('aria-label', number);
      const choices: Array<[ConflictChoice, string]> = [
        ['ours', texts.keepOurs], ['theirs', texts.keepTheirs], ['both', this.edited ? texts.keepEdit : texts.keepBoth],
      ];
      if (!this.edited && !this.empty && !this.otherEmpty) choices.push(['swapped', texts.keepSwapped]);
      for (const [choice, label] of choices) {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'ui mini basic button';
        button.textContent = label;
        button.addEventListener('click', () => resolve(view, this.id, choice));
        buttons.append(button);
      }
      el.append(buttons);
      return el;
    }

    override get estimatedHeight() { return 36 }
  }

  const buildDecorations = (state: EditorState): DecorationSet => {
    const ranges = [];
    for (const region of state.field(field)) {
      const order = -9000 + Math.min(region.id, 4000) * 2; // empty sides put several widgets at one position
      ranges.push(
        Decoration.widget({widget: new SideWidget(region, 'ours'), block: true, side: order}).range(region.from),
        Decoration.widget({widget: new SideWidget(region, 'theirs'), block: true, side: order + 1}).range(region.mid),
      );
      for (let pos = region.from; pos < region.to;) {
        const line = state.doc.lineAt(pos);
        ranges.push(Decoration.line({class: pos < region.mid ? 'cm-conflict-line-ours' : 'cm-conflict-line-theirs'}).range(line.from));
        pos = line.to + 1;
      }
    }
    return Decoration.set(ranges, true);
  };
  const decorations = StateField.define<DecorationSet>({
    create: buildDecorations,
    update: (value, tr) => tr.startState.field(field) === tr.state.field(field) ? value : buildDecorations(tr.state),
    provide: (self) => EditorView.decorations.from(self),
  });

  return {
    extension: [field, undoRegions, decorations],
    regions: (state) => state.field(field),
    focus(view, id) {
      const region = view.state.field(field).find((item) => item.id === id)!;
      view.dispatch({effects: EditorView.scrollIntoView(region.from, {y: 'center'})}); // also renders the lines around it
      view.dom.querySelector<HTMLElement>(`.cm-conflict-ours[data-conflict="${CSS.escape(String(id))}"] button`)?.focus();
    },
  };
}
