import {editTargets, moveColumn, moveFocus, withColumns} from './issue-table-grid.ts';

test('moveFocus stays inside the grid', () => {
  expect(moveFocus({row: 0, col: 0}, 'ArrowUp', 3, 4, false)).toEqual({row: 0, col: 0});
  expect(moveFocus({row: 2, col: 3}, 'ArrowRight', 3, 4, false)).toEqual({row: 2, col: 3});
  expect(moveFocus({row: 1, col: 2}, 'End', 3, 4, true)).toEqual({row: 2, col: 3});
  expect(moveFocus({row: 1, col: 2}, 'Home', 3, 4, false)).toEqual({row: 1, col: 0});
  expect(moveFocus({row: 1, col: 2}, 'a', 3, 4, false)).toBeNull();
});

test('editTargets applies to the selection only when the edited row is in it', () => {
  expect(editTargets(5, new Set([5, 7]))).toEqual([5, 7]);
  expect(editTargets(6, new Set([5, 7]))).toEqual([6]);
});

test('withColumns keeps filters and drops the page', () => {
  expect(withColumns('state=open&field.3=a&page=4', ['title', 'field.3'])).toBe('state=open&field.3=a&columns=title%2Cfield.3');
});

test('moveColumn keeps title first', () => {
  expect(moveColumn(['title', 'state', 'labels'], 'labels', -1)).toEqual(['title', 'labels', 'state']);
  expect(moveColumn(['title', 'state', 'labels'], 'state', -1)).toEqual(['title', 'state', 'labels']);
});
