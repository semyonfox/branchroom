import {showDropdownItem} from '../modules/dropdown.ts';

export type PaletteControl = {
  label: string,
  under: string, // the heading it sits below, or whose comment it is in
  opens: boolean, // choosing it opens something. anything else only gets the focus, so nothing is sent by the palette
  el: HTMLElement,
};

const controls = 'button, summary, .button, .btn, .item[data-tab], .item[data-clipboard-text], .item[data-clipboard-target], .item[data-global-click], label.item, .show-modal, .show-panel, .link-action, a.item[href], .ui.dropdown';
const fields = 'input:not([type="hidden"]), textarea, select';
const headings = 'h1, h2, h3, h4, h5, legend';
const openers = '.show-modal, .show-panel, summary, .ui.dropdown, .item[data-tab], [data-modal], [aria-haspopup]:not([aria-haspopup="false"])';
// menu items that copy, start writing or filter a list. there is nothing to confirm
const harmless = '.item[data-clipboard-text], .item[data-clipboard-target], .item[data-global-click], label.item';
// text people wrote, and what a dialog asks once it is open
const skipped = '.markup, .code-view, .diff-file-body, .combo-markdown-editor, .cm-editor, dialog, template, .cancel, .tw-sr-only';
const disabled = ':disabled, .disabled, [aria-disabled="true"]';
const maxAlike = 5;

function textOf(el: Element | null | undefined): string {
  if (!el) return '';
  const copy = el.cloneNode(true) as Element;
  for (const extra of copy.querySelectorAll('svg, kbd, .menu, .help, .label, .right, button, .button, select, textarea, dialog, template, .tippy-target')) extra.remove();
  const text = copy.textContent.trim().replace(/\s+/g, ' ');
  return text.length > 100 ? `${text.slice(0, 99)}…` : text;
}

// a button with only an icon is named by its tooltip, or by the dialog it opens
function nameOf(el: Element): string {
  const named = el.closest('[data-palette-action]')?.getAttribute('data-palette-action') || el.getAttribute('aria-label') || textOf(el);
  if (named) return named;
  const inner = el.querySelector(':scope > button, :scope > [aria-label], :scope > [data-tooltip-content]');
  for (const part of inner ? [el, inner] : [el]) {
    const name = part.getAttribute('aria-label') || part.getAttribute('data-tooltip-content') || part.getAttribute('title') || part.getAttribute('data-modal-confirm-header') || (part === inner && textOf(part));
    if (name) return name;
  }
  const dialog = el.getAttribute('data-modal') || el.getAttribute('data-modal-confirm');
  return dialog?.startsWith('#') ? textOf(el.ownerDocument.querySelector(`${dialog} > .header`)) : '';
}

// what a button in a list or table is about
function rowName(el: Element): string {
  const row = el.closest('tr, .flex-item, .items-with-main > .item');
  const title = row?.querySelector('.item-title, .flex-item-title');
  return title ? textOf(title) : Array.from(row?.querySelectorAll('td') ?? [], textOf).find((text) => /\p{L}{2}/u.test(text)) ?? '';
}

function fieldName(el: Element): string {
  const own = el.id && el.ownerDocument.querySelector(`label[for="${CSS.escape(el.id)}"]`);
  return textOf(own || el.closest('label') || el.closest('.ui.checkbox')?.querySelector('label') || el.closest('.field')?.querySelector('label')) ||
    el.getAttribute('aria-label') || el.getAttribute('placeholder') || el.getAttribute('title') || textOf(el.closest('dd')?.previousElementSibling);
}

const panelButton = (panel: Element) => panel.id ? panel.ownerDocument.querySelector<HTMLElement>(`.show-panel[data-panel="#${CSS.escape(panel.id)}"]`) : null;
const tabButton = (panel: Element) => panel.ownerDocument.querySelector<HTMLElement>(`.item[data-tab="${CSS.escape(panel.getAttribute('data-tab') ?? '')}"]`);

// the switch or choice that turns a greyed out part of a form on
function switchFor(el: Element): HTMLElement | null {
  for (let part = el.closest('fieldset:disabled, .field.disabled'); part; part = part.parentElement!.closest('fieldset:disabled, .field.disabled')) {
    // a pair of radios both name the two parts, "true" turns on the target and "false" the context
    const input = part.id && part.ownerDocument.querySelector<HTMLElement>(`input:is([data-target="#${CSS.escape(part.id)}"]:not([type="radio"][value="false"]), [data-context="#${CSS.escape(part.id)}"][value="false"]):enabled`);
    if (input) return input;
  }
  return null;
}

// what has to be opened first to see it, outermost first. null when the page hides it for another reason
function wayTo(el: HTMLElement): (() => void)[] | null {
  const steps: (() => void)[] = [];
  for (let at = el.parentElement; at; at = at.parentElement) {
    const parent = at;
    if (parent.matches('details:not([open])') && !(el.matches('summary') && el.parentElement === parent)) steps.unshift(() => parent.setAttribute('open', ''));
    else if (parent.matches('.ui.tab:not(.active)')) steps.unshift(() => tabButton(parent)?.click());
    else if (parent.matches('.tw-hidden, [hidden]')) {
      const button = panelButton(parent);
      if (!button) return null;
      steps.unshift(() => button.click());
    } else if (parent.matches('.ui.dropdown') && el.closest('.menu')) steps.unshift(() => showDropdownItem(el));
  }
  return steps;
}

function isShown(el: HTMLElement): boolean {
  if (el.matches('.tw-hidden, [hidden]')) return false;
  const steps = wayTo(el);
  if (!steps) return false;
  // a page that was only read has no layout. on a phone some buttons have a second copy that is not displayed
  return steps.length > 0 || !el.ownerDocument.defaultView || el.checkVisibility();
}

function readControl(el: HTMLElement): Pick<PaletteControl, 'label' | 'opens'> | null {
  const dropdown = el.closest<HTMLElement>('.ui.dropdown');
  // the values of a picker belong to the picker, a menu of actions has items of its own
  if (dropdown && dropdown !== el && (!el.closest('.menu') || el.matches('input:not([type="radio"], [type="checkbox"]), textarea, select') || dropdown.matches('.selection') || el.closest('.issue-sidebar-combo') || el.hasAttribute('data-value'))) return null;
  if (el.matches(fields) && el.closest('label.item')) return null; // the item stands for it
  if (el.matches(fields)) return {label: fieldName(el), opens: false};
  if (el.matches('.ui.dropdown')) return {label: el.matches('.selection') ? fieldName(el) : nameOf(el), opens: true};
  if (el.matches('.link-action')) return {label: nameOf(el), opens: ['data-modal-confirm', 'data-modal-confirm-content'].some((name) => el.getAttribute(name))};
  const href = el.getAttribute('href');
  return {label: nameOf(el), opens: el.matches(`${openers}, ${harmless}`) || Boolean(href && href !== '#')};
}

const alike = (control: PaletteControl) => `${control.label}\n${control.under}`;

function distance(el: HTMLElement): number {
  const {top} = (el.closest('.menu')?.parentElement ?? el).getBoundingClientRect();
  return Math.abs(top - window.innerHeight / 2);
}

// everything on a page that can be opened, filled in or pressed, read from the page itself so it can't miss one or offer what isn't there
export function pageControls(doc: Document): PaletteControl[] {
  const found = new Map<string, PaletteControl[]>();
  const root = doc.querySelector('.page-content');
  let heading = '';
  for (const el of root?.querySelectorAll<HTMLElement>(`${controls}, ${fields}, ${headings}`) ?? []) {
    if (el.closest(skipped) || (el.closest(disabled) && !switchFor(el)) || !isShown(el)) continue;
    const isHeading = el.matches(headings);
    if (isHeading) heading = textOf(el);
    const read = isHeading ? {label: heading, opens: false} : readControl(el);
    if (!read?.label) continue;
    const comment = el.closest('.comment, .timeline-item')?.querySelector('.comment-header-left, .comment-header');
    const under = (comment ? textOf(comment) : rowName(el)) || heading;
    const control = {label: read.label, opens: read.opens && !el.closest(disabled), under: under === read.label ? '' : under, el};
    const key = alike(control);
    found.set(key, [...(found.get(key) ?? []), control]);
  }
  return [...found.values()].flatMap((group) => {
    if (group.length === 1) return group;
    // nobody can tell these apart in a list. on this page the nearest ones are meant, elsewhere it leads to the first of them
    if (!doc.defaultView) return group.slice(0, 1).map((control) => ({...control, opens: false}));
    if (group.length <= maxAlike) return group;
    return group.map((control) => ({control, far: distance(control.el)})).sort((a, b) => a.far - b.far).slice(0, maxAlike).map(({control}) => control);
  });
}

// Enter may still be down when a dialog opens, and holding it would press the button that has focus there
function ignoreHeldEnter() {
  const ignore = (event: KeyboardEvent) => {
    if (event.key === 'Enter' && event.repeat) event.preventDefault();
  };
  document.addEventListener('keydown', ignore, {capture: true});
  document.addEventListener('keyup', () => document.removeEventListener('keydown', ignore, {capture: true}), {capture: true, once: true});
}

function focusOn(el: HTMLElement) {
  el.focus({preventScroll: true});
  if (document.activeElement === el) return;
  el.tabIndex = -1;
  el.focus({preventScroll: true});
}

export function goToControl({el, opens}: PaletteControl) {
  ignoreHeldEnter();
  const inMenu = el.closest('.ui.dropdown .menu');
  const isDropdown = el.matches('.ui.dropdown');
  if (opens && inMenu && !isDropdown) {
    el.click();
    return;
  }
  for (const step of wayTo(el) ?? []) step();
  if (inMenu && !isDropdown) return;
  el.scrollIntoView({block: 'center'});
  if (!isDropdown) focusOn(switchFor(el) ?? el); // also where the focus returns to when a dialog closes
  if (opens) {
    if (el.localName === 'summary') el.parentElement!.setAttribute('open', '');
    else el.click();
    if (isDropdown) return;
  }
  const row = el.closest('.field') ?? el;
  row.classList.add('forge-palette-found');
  row.addEventListener('animationend', () => row.classList.remove('forge-palette-found'), {once: true});
}

export function controlLink(page: string, control: Pick<PaletteControl, 'label' | 'under'>): string {
  return `${page}#${new URLSearchParams({go: control.label, under: control.under})}`;
}

// a link made by controlLink. it opens or focuses, and never presses anything that sends
export function followControlLink() {
  const params = new URLSearchParams(window.location.hash.slice(1));
  const label = params.get('go');
  const same = pageControls(document).filter((control) => control.label === label);
  const exact = same.find((item) => item.under === params.get('under'));
  const control = exact ?? same[0];
  window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search); // reloading shouldn't open it again
  if (!control) return;
  const unsure = same.filter((item) => alike(item) === alike(control)).length > 1;
  goToControl({...control, opens: control.opens && Boolean(exact) && !unsure && control.el.matches(`${openers}, .link-action`)}); // a link only opens a dialog, menu or panel
  // anyone can send a link, so Enter alone must not confirm what it opened
  const focused = document.activeElement;
  if (focused?.matches('dialog .ok')) focused.closest('dialog')!.querySelector<HTMLElement>('.cancel')?.focus();
}
