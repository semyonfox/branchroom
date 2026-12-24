import {toggleElem} from '../utils/dom.ts';

export function initInbox() {
  const form = document.querySelector<HTMLFormElement>('.forge-inbox-form');
  if (!form) return;
  const rows = Array.from(form.querySelectorAll<HTMLElement>('.forge-inbox-row'));
  if (!rows.length) return;
  const toolbar = form.querySelector<HTMLElement>('.forge-inbox-bulk')!;
  const reason = form.querySelector<HTMLSelectElement>('[name="reason"]')!;
  function updateSelection() {
    const selected = Boolean(form!.querySelector('input[name="items"]:checked'));
    toggleElem(toolbar, selected);
    for (const button of toolbar.querySelectorAll<HTMLButtonElement>('button[name="action"]')) {
      button.disabled = !selected || (button.value === 'close' && !reason.value);
    }
  }
  form.addEventListener('change', updateSelection);
  updateSelection();
  // rows for runs have nothing to select
  const checkboxIn = (row: HTMLElement) => row.querySelector<HTMLInputElement>('input[name="items"]');
  const actions: Record<string, string> = {e: 'done', s: 'snooze-day', a: 'assign'};
  let current = 0;
  document.addEventListener('keydown', (event) => {
    if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
    const target = event.target instanceof Element ? event.target : document.body;
    if (target.closest('input:not([type="checkbox"]), textarea, select, [contenteditable="true"], dialog[open]')) return;
    const key = event.key.toLowerCase();
    if (!['j', 'k', 'x', 'enter'].includes(key) && !actions[key]) return;
    // Enter belongs to the link or button that has focus
    if (key === 'enter' && target.closest('a[href], button, input, summary, label, [role="button"]')) return;
    const focused = rows.indexOf(target.closest<HTMLElement>('.forge-inbox-row')!);
    if (focused >= 0) current = focused;
    event.preventDefault();
    if (key === 'j' || key === 'k') {
      current = Math.max(0, Math.min(rows.length - 1, current + (key === 'j' ? 1 : -1)));
      rows[current].focus();
    } else if (key === 'x') {
      const checkbox = checkboxIn(rows[current]);
      if (!checkbox) return;
      checkbox.checked = !checkbox.checked;
      updateSelection();
    } else if (key === 'enter') {
      rows[current].querySelector<HTMLAnchorElement>('.forge-inbox-primary')!.click();
    } else {
      // without a selection the key acts on the focused row
      if (!form.querySelector('input[name="items"]:checked')) {
        const checkbox = focused >= 0 ? checkboxIn(rows[focused]) : null;
        if (!checkbox) return;
        checkbox.checked = true;
        updateSelection();
      }
      form.requestSubmit(form.querySelector<HTMLButtonElement>(`button[name="action"][value="${CSS.escape(actions[key])}"]`));
    }
  });
}
