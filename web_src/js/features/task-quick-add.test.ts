import {expect, test} from 'vitest';
import {parseQuickAddInput} from './task-quick-add.ts';
import {initTaskManagement} from './task-shortcuts.ts';

test('parseQuickAddInput extracts priority, due date, labels, assignees, type, recurrence, and parent', () => {
  const now = new Date(2026, 11, 11);
  const parsed = parseQuickAddInput('Fix login timeout p1 type:bug every:weekly due:tomorrow @alice #bug #auth ^42', now);
  expect(parsed).toMatchObject({
    title: 'Fix login timeout',
    priority: 4,
    priorityLabel: 'urgent',
    dueDate: '2026-12-12',
    labels: ['bug', 'auth'],
    assignees: ['alice'],
    parentIndex: 42,
    issueType: 'bug',
    recurRule: 'weekly',
  });
  expect(parsed.chips.map((chip) => chip.token)).toEqual([
    'p1', 'type:bug', 'every:weekly', 'due:tomorrow', '@alice', '#bug', '#auth', '^42',
  ]);
});

test('parseQuickAddInput handles relative days, weekdays, and explicit dates', () => {
  const now = new Date(2026, 11, 11);
  expect(parseQuickAddInput('Ship release due:3d !high', now)).toMatchObject({
    title: 'Ship release',
    priority: 3,
    priorityLabel: 'high',
    dueDate: '2026-12-14',
  });
  expect(parseQuickAddInput('Standup prep due:mon p3', now)).toMatchObject({
    title: 'Standup prep',
    priority: 2,
    dueDate: '2026-12-14',
  });
  expect(parseQuickAddInput('Audit due:2027-01-15 p4', now)).toMatchObject({
    title: 'Audit',
    priority: 1,
    dueDate: '2027-01-15',
  });
});

test('parseQuickAddInput preserves numeric #123 references in title', () => {
  const parsed = parseQuickAddInput('Follow up on #123 with tests');
  expect(parsed.title).toBe('Follow up on #123 with tests');
  expect(parsed.labels).toEqual([]);
});

test('parseQuickAddInput accepts prefix-free dates and bare every weekly', () => {
  const now = new Date(2026, 11, 11);
  const today = parseQuickAddInput('Write notes today', now);
  expect(today).toMatchObject({title: 'Write notes', dueDate: '2026-12-11'});
  expect(today.chips.map((chip) => chip.token)).toEqual(['today']);
  expect(parseQuickAddInput('Write notes tomorrow', now).dueDate).toBe('2026-12-12');
  expect(parseQuickAddInput('Write notes tmr', now).dueDate).toBe('2026-12-12');
  expect(parseQuickAddInput('Plan nextweek', now)).toMatchObject({title: 'Plan', dueDate: '2026-12-18'});
  expect(parseQuickAddInput('Meet mon', now).dueDate).toBe('2026-12-14');
  expect(parseQuickAddInput('Wait 3d', now)).toMatchObject({title: 'Wait', dueDate: '2026-12-14'});
  expect(parseQuickAddInput('Standup sun', now).dueDate).toBe('2026-12-13');
  const weekly = parseQuickAddInput('Digest every weekly', now);
  expect(weekly).toMatchObject({title: 'Digest', recurRule: 'weekly'});
  expect(weekly.chips.map((chip) => chip.token)).toEqual(['every weekly']);
  expect(parseQuickAddInput('Standup every', now).title).toBe('Standup every');
});

test('the c key on a project board adds the card to that board', () => {
  document.body.innerHTML = `<button type="button" class="js-task-quick-add-trigger" data-quick-add-url="/o/r/issues/quick" data-project-id="7" data-column-id="3"></button>`;
  initTaskManagement();
  document.body.dispatchEvent(new KeyboardEvent('keydown', {key: 'c', bubbles: true, cancelable: true}));
  const form = document.querySelector('.task-quick-add-form')!;
  expect(form.getAttribute('data-project-id')).toBe('7');
  expect(form.getAttribute('data-column-id')).toBe('3');
});
