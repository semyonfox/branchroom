export type GridPos = {row: number, col: number};

// moveFocus maps a navigation key to the next cell. Column 0 is the row selection checkbox.
export function moveFocus(pos: GridPos, key: string, rowCount: number, colCount: number, ctrl: boolean): GridPos | null {
  const clamp = (v: number, max: number) => Math.max(0, Math.min(max - 1, v));
  switch (key) {
    case 'ArrowUp': return {row: clamp(pos.row - 1, rowCount), col: pos.col};
    case 'ArrowDown': return {row: clamp(pos.row + 1, rowCount), col: pos.col};
    case 'ArrowLeft': return {row: pos.row, col: clamp(pos.col - 1, colCount)};
    case 'ArrowRight': return {row: pos.row, col: clamp(pos.col + 1, colCount)};
    case 'Home': return ctrl ? {row: 0, col: 0} : {row: pos.row, col: 0};
    case 'End': return ctrl ? {row: rowCount - 1, col: colCount - 1} : {row: pos.row, col: colCount - 1};
    default: return null;
  }
}

// editTargets applies an edit to every selected row when the edited row is one of them
export function editTargets(index: number, selected: ReadonlySet<number>): number[] {
  return selected.has(index) && selected.size > 1 ? [...selected] : [index];
}

// withColumns returns the query string with the chosen columns, dropping the page so the view starts at the top
export function withColumns(query: string, columns: string[]): string {
  const params = new URLSearchParams(query);
  params.set('columns', columns.join(','));
  params.delete('page');
  return params.toString();
}

export function moveColumn(columns: string[], key: string, delta: number): string[] {
  const from = columns.indexOf(key);
  const to = from + delta;
  if (from <= 0 || to <= 0 || to >= columns.length) return columns; // title stays first
  const next = [...columns];
  next.splice(from, 1);
  next.splice(to, 0, key);
  return next;
}
