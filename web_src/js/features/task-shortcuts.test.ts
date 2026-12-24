import {initTaskManagement} from './task-shortcuts.ts';

test('a follow-up branch keeps the issue key and starts at the selected branch', () => {
  document.body.innerHTML = `<button class="js-task-copy-branch" data-issue-index="42" data-issue-type="bug" data-issue-title="Fix totals"></button>
    <dialog id="task-branch">
      <form data-base-action="/team/club/branches/_new/branch/">
        <select id="task-branch-source">
          <option value="main">main</option>
          <option value="bug/42-fix-totals">bug/42-fix-totals</option>
          <option value="bug/42-fix-totals-2">bug/42-fix-totals-2</option>
        </select>
        <input id="task-branch-name">
      </form>
    </dialog>`;
  initTaskManagement();
  const form = document.querySelector('form')!;
  const input = form.querySelector('input')!;
  expect(input.value).toBe('bug/42-fix-totals-3');
  expect(input.selectionStart).toBe(0);
  form.querySelector('select')!.selectedIndex = 1;
  form.addEventListener('submit', (event) => event.preventDefault());
  form.requestSubmit();
  expect(form.getAttribute('action')).toBe('/team/club/branches/_new/branch/bug/42-fix-totals');
});

test('enter and space stay with a focused control once a row has been picked', () => {
  document.body.innerHTML = `<div class="js-task-list-row" tabindex="-1">
      <a class="list-item-large-title" href="#issue-1">First issue</a>
    </div>
    <button type="button">Close issue</button>`;
  initTaskManagement();
  const press = (target: Element, key: string) => {
    const event = new KeyboardEvent('keydown', {key, bubbles: true, cancelable: true});
    target.dispatchEvent(event);
    return event.defaultPrevented;
  };

  const row = document.querySelector('.js-task-list-row')!;
  expect(press(document.body, 'j')).toBe(true);
  expect(row.classList.contains('task-row-focused')).toBe(true);

  const button = document.querySelector('button')!;
  expect(press(button, 'Enter')).toBe(false);
  expect(press(button, ' ')).toBe(false);
  expect(window.location.hash).toBe('');
});
