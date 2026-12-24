import {test, expect} from '@playwright/test';
import {login, apiCreateRepo, apiCreateUser, apiUserHeaders, randomString} from './utils.ts';

test('star and watch a repository', async ({page, request}) => {
  const owner = `sw-owner-${randomString(8)}`;
  const repoName = `e2e-star-watch-${randomString(8)}`;
  await apiCreateUser(request, owner);
  await Promise.all([
    apiCreateRepo(request, {name: repoName, autoInit: false, headers: apiUserHeaders(owner)}),
    login(page),
  ]);
  await page.goto(`/${owner}/${repoName}`);

  // exact match so "Star"/"Watch" don't also match "Unstar"/"Watching"
  await page.getByRole('button', {name: 'Star 0', exact: true}).press('Enter');
  await expect(page.getByRole('button', {name: 'Unstar 1', exact: true})).toBeFocused();

  const more = page.getByRole('button', {name: 'More', exact: true});
  await more.press('Enter');
  const watch = page.getByRole('menuitem', {name: /^Watch \d+$/});
  await expect(watch).toBeFocused();
  await watch.press('Escape');
  await expect(more).toBeFocused();
  await expect(more).toHaveAttribute('aria-expanded', 'false');
  await more.click();
  await watch.click();
  await page.getByRole('menuitem', {name: 'All activity', exact: true}).click();
  await more.click();
  await expect(page.getByRole('menuitem', {name: /^Watching \d+$/})).toBeVisible();
});
