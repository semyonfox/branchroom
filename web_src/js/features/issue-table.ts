import {createApp} from 'vue';
import {registerGlobalInitFunc} from '../modules/observer.ts';
import {POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';

function fieldInputValue(input: HTMLInputElement | HTMLSelectElement): string {
  if (input instanceof HTMLInputElement && input.type === 'checkbox') return input.checked ? 'true' : '';
  return input.value;
}

function setFieldInputValue(input: HTMLInputElement | HTMLSelectElement, value: string) {
  if (input instanceof HTMLInputElement && input.type === 'checkbox') input.checked = value !== '';
  else input.value = value;
  input.setAttribute('data-value', value);
}

async function saveIssueField(input: HTMLInputElement | HTMLSelectElement) {
  const value = fieldInputValue(input);
  const expected = input.getAttribute('data-value')!;
  if (value === expected) return;
  const form = new FormData();
  form.set('field', input.getAttribute('data-field')!);
  form.set('value', value);
  form.set('expected', expected);
  input.disabled = true;
  try {
    const resp = await POST(input.getAttribute('data-url')!, {data: form});
    if (resp.ok) {
      input.setAttribute('data-value', value);
      return;
    }
    const body: {errorMessage?: string, current?: string} = await resp.json();
    if (resp.status === 409) setFieldInputValue(input, body.current ?? '');
    showErrorToast(body.errorMessage ?? `HTTP ${resp.status}`);
  } catch (err) {
    showErrorToast(String(err));
  } finally {
    input.disabled = false;
  }
}

export function initIssueTable() {
  registerGlobalInitFunc('initIssueTable', async (el: HTMLElement) => {
    const {default: IssueTable} = await import('../components/IssueTable.vue');
    const data = JSON.parse(el.getAttribute('data-props')!);
    createApp(IssueTable, {data}).mount(el);
  });

  document.addEventListener('change', (e) => {
    const input = e.target;
    if (!(input instanceof HTMLInputElement || input instanceof HTMLSelectElement)) return;
    if (!input.classList.contains('js-issue-field-input')) return;
    saveIssueField(input);
  });
}
