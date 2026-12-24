import {registerGlobalEventFunc} from '../modules/observer.ts';

export function initSkipLink() {
  registerGlobalEventFunc('click', 'skipToContent', (_el, e: Event) => {
    e.preventDefault();
    const main = document.querySelector<HTMLElement>('[role="main"]');
    // a repository repeats its own header and tabs on every page
    const content = main?.querySelector<HTMLElement>(':scope > .secondary-nav + *') ?? main;
    if (!content) return;
    content.tabIndex = -1;
    content.focus();
  });
}
