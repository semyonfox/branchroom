import {expect, test} from 'vitest';
import {parseQuickAddInput} from './task-quick-add.ts';

test('parseQuickAddInput extracts priority, due date, labels, assignees, type, recurrence, and parent', () => {
  const now = new Date(2026, 11, 11);
  const parsed = parseQuickAddInput('Fix login timeout p1 type:bug every:weekly due:tomorrow @alice #bug #auth ^42', now);
  expect(parsed).toEqual({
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
