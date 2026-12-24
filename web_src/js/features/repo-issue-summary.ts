// the status card and the next step are rendered with the page, so they are a step behind once something else on it has changed
export function refreshIssueSummary(freshPage: Document) {
  for (const selector of ['.forge-status-card', '.forge-next-step']) {
    const stale = document.querySelector(selector);
    const fresh = freshPage.querySelector(selector);
    if (stale && fresh && !stale.contains(document.activeElement) && !stale.querySelector('#pull-desc-editor:not(.tw-hidden)')) stale.replaceWith(fresh);
  }
}
