import {svg} from '../svg.ts';
import {registerAsyncHashChangeListener} from '../modules/hashchange.ts';
import {toggleElem} from '../utils/dom.ts';

// Rendered content from users have IDs prefixed with `user-content-` to avoid conflicts with other IDs on the page.
// - security concern: elements with IDs can affect frontend logic, for example: sending requests.
// To make end users have better experience, the prefixes are stripped from the href attributes of links.
// The same as GitHub: backend generates anchor `id="user-content-faq"` but the link shown to users is `href="#faq"`.
//
// At the moment, the anchor processing works like this:
// - backend adds `user-content-` prefix for elements like `<h1 id>` and `<a href>`
// - js adds the `user-content-` prefix to user-generated `<a name>` targets
// - js intercepts the hash navigation on page load and whenever a link is clicked
//   to add the prefix so the correct prefixed `id`/`name` element is focused
//
// TODO: ideally, backend should be able to generate elements with necessary anchors,
// backend doesn't need to add the prefix to `href`, then frontend doesn't need to spend
// time on adding new elements or removing the prefixes.

const addPrefix = (str: string): string => `user-content-${str}`;
const removePrefix = (str: string): string => str.replace(/^user-content-/, '');
const hasPrefix = (str: string): boolean => str.startsWith('user-content-');

// respect the `user-content` prefix that exists on the target
export function findMarkupAnchor(encodedId: string): HTMLElement | null {
  // FIXME: need to rewrite this function with new a better markup anchor generation logic, too many tricks here
  let elemId: string | undefined;
  try {
    elemId = decodeURIComponent(encodedId);
  } catch {} // ignore the errors, since the "encodedId" is from user's input
  if (!elemId) return null;

  const prefixedId = addPrefix(elemId);
  let el = document.querySelector<HTMLElement>(`#${CSS.escape(prefixedId)}`);

  // check for matching user-generated `a[name]`
  el = el ?? document.querySelector(`a[name="${CSS.escape(prefixedId)}"]`);

  // compat for links with old 'user-content-' prefixed hashes
  return (!el && hasPrefix(elemId)) ? document.querySelector<HTMLElement>(`#${CSS.escape(elemId)}`) : el;
}

export function initMarkupExpansion(body: HTMLElement, button: HTMLButtonElement, limit: number) {
  const content = body.querySelector<HTMLElement>('.markup')!;
  const setExpanded = (expanded: boolean) => {
    body.classList.toggle('markup-collapsed', !expanded && !button.classList.contains('tw-hidden'));
    button.setAttribute('aria-expanded', String(expanded));
    button.textContent = button.getAttribute(expanded ? 'data-show-less' : 'data-show-more');
  };
  const measure = () => {
    const long = content.scrollHeight > limit;
    toggleElem(button, long);
    setExpanded(long && button.getAttribute('aria-expanded') === 'true');
  };
  new ResizeObserver(measure).observe(content);
  measure();

  button.addEventListener('click', () => setExpanded(button.getAttribute('aria-expanded') !== 'true'));
  body.addEventListener('focusin', (e) => {
    if (!(e.target instanceof HTMLElement) || !body.classList.contains('markup-collapsed')) return;
    if (e.target.getBoundingClientRect().bottom > body.getBoundingClientRect().bottom) {
      setExpanded(true);
      e.target.scrollIntoView({block: 'center'});
    }
  });
  registerAsyncHashChangeListener(async () => {
    const target = document.querySelector(':target') ?? findMarkupAnchor(window.location.hash.substring(1));
    if (target && body.contains(target)) {
      setExpanded(true);
      await document.fonts.ready;
      target.scrollIntoView();
    }
  });
}

export function initMarkupAnchors(): void {
  const markupEls = document.querySelectorAll('.markup');
  if (!markupEls.length) return;

  for (const markupEl of markupEls) {
    // create link icons for markup headings, the resulting link href will remove `user-content-`
    for (const heading of markupEl.querySelectorAll('h1, h2, h3, h4, h5, h6')) {
      if (!heading.id) continue;
      const a = document.createElement('a');
      a.classList.add('anchor');
      a.setAttribute('aria-labelledby', heading.id);
      a.setAttribute('href', `#${encodeURIComponent(removePrefix(heading.id))}`);
      a.innerHTML = svg('octicon-link');
      heading.prepend(a);
    }

    // remove `user-content-` prefix from links so they don't show in url bar when clicked
    for (const a of markupEl.querySelectorAll<HTMLAnchorElement>('a[href^="#"]')) {
      const href = a.getAttribute('href');
      if (!href?.startsWith('#user-content-')) continue;
      a.setAttribute('href', `#${removePrefix(href.substring(1))}`);
    }

    // add `user-content-` prefix to user-generated `a[name]` link targets
    // TODO: this prefix should be added in backend instead
    for (const a of markupEl.querySelectorAll<HTMLAnchorElement>('a[name]')) {
      const name = a.getAttribute('name');
      if (!name) continue;
      a.setAttribute('name', addPrefix(name));
    }

    for (const a of markupEl.querySelectorAll<HTMLAnchorElement>('a[href^="#"]')) {
      a.addEventListener('click', () => {
        findMarkupAnchor(a.hash.substring(1))?.scrollIntoView();
      });
    }
  }

  // scroll to anchor unless the browser has already scrolled somewhere during page load
  if (!document.querySelector(':target')) {
    findMarkupAnchor(window.location.hash.substring(1))?.scrollIntoView();
  }
}
