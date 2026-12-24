import dayjs from 'dayjs';
import {toggleElem} from '../../utils/dom.ts';
import type {ManipulateType} from 'dayjs';

export function initExpiresField(el: HTMLElement) {
  const select = el.querySelector('select')!;
  const expiresInput = el.querySelector<HTMLInputElement>('input[name=expires]')!;
  const dateInput = el.querySelector<HTMLInputElement>('input[type=date]')!;
  const preview = el.querySelector('.expires-preview')!;
  const max = Number(el.getAttribute('data-expires-max')) || Infinity;

  const render = () => {
    const isCustom = select.value === 'custom';
    dateInput.required = isCustom;
    toggleElem(dateInput, isCustom);
    toggleElem(preview, Boolean(select.value) && !isCustom);
    preview.querySelector('relative-time')!.setAttribute('datetime', expiresInput.value);
  };

  dateInput.min = dayjs().format('YYYY-MM-DD');
  if (Number(expiresInput.value)) {
    select.value = 'custom';
    dateInput.value = dayjs.unix(Number(expiresInput.value)).format('YYYY-MM-DD');
  }
  if (max !== Infinity) {
    dateInput.max = dayjs.unix(max).format('YYYY-MM-DD');
    select.options[0].disabled = true; // no end date
  }
  render();

  el.addEventListener('change', () => {
    if (select.value !== 'custom') {
      const [amount, unit] = select.value.split('-');
      dateInput.value = amount ? dayjs().add(Number(amount), unit as ManipulateType).format('YYYY-MM-DD') : '';
      if (dateInput.max && dateInput.value > dateInput.max) dateInput.value = dateInput.max; // the browser won't submit a date past max
    }
    expiresInput.value = dateInput.value ? String(Math.min(dayjs(dateInput.value).endOf('day').unix(), max)) : '';
    render();
  });
  if (max !== Infinity && !select.value) {
    select.value = '1-month';
    el.dispatchEvent(new Event('change'));
  }
}
