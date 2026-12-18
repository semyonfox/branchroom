import {initTaskManagement} from './task-shortcuts.ts';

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
