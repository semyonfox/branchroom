import {env} from 'node:process';
import {test, expect, type APIRequestContext} from '@playwright/test';
import {
  apiCreateBranchProtection, apiCreateFiles, apiCreatePR, apiCreateRepo, apiHeaders, assertNoJsError, login, randomString,
} from './utils.ts';

const owner = env.GITEA_TEST_E2E_USER;

async function apiCreateMergeablePR(request: APIRequestContext, prepareRepo?: (repo: string) => Promise<unknown>, base = 'main') {
  const repo = `e2e-merge-box-${randomString(8)}`;
  await apiCreateRepo(request, {name: repo});
  await Promise.all([
    apiCreateFiles(request, owner, repo, [{path: 'feat.txt', content: 'feature\n'}], {branch: 'main', newBranch: 'feat'}),
    prepareRepo?.(repo),
  ]);
  return `/${owner}/${repo}/pulls/${await apiCreatePR(request, owner, repo, 'feat', base, 'merge box test')}`;
}

test('auto-merge can be canceled before a squash bypass merge', async ({page, request}) => {
  const [prLink] = await Promise.all([
    apiCreateMergeablePR(request, (repo) => apiCreateBranchProtection(request, owner, repo, 'main', {required_approvals: 1})),
    login(page),
  ]);
  await page.goto(prLink, {waitUntil: 'commit'});

  await page.getByRole('button', {name: 'Enable auto-merge (merge commit)'}).click();
  await page.getByRole('button', {name: 'Confirm auto-merge (merge commit)'}).click();
  await expect(page.getByText('enabled auto-merge (merge commit)')).toBeVisible();
  await page.waitForLoadState();
  await page.getByRole('button', {name: 'View command line instructions.'}).press('Enter');
  const commandDialog = page.getByRole('dialog', {name: 'Command line instructions'});
  await expect(commandDialog.getByRole('heading', {name: 'Checkout', exact: true})).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(commandDialog).toBeHidden();
  await page.getByRole('button', {name: 'Disable auto-merge'}).click();
  await expect(page.getByText('disabled auto-merge')).toBeVisible();

  await page.getByRole('button', {name: 'Select merge style'}).click();
  await page.getByRole('menuitemradio', {name: /^Create squash commit/}).click();
  await page.getByLabel('Merge without waiting for requirements to be met (bypass rules)').check();
  await page.getByRole('button', {name: 'Bypass rules and merge (squash)'}).click();
  await page.getByRole('button', {name: 'Confirm bypass rules and merge (squash)'}).click();

  await expect(page.getByText('Merged', {exact: true})).toBeVisible();
  await assertNoJsError(page);
});

test('outdated branch can be rebased from the update style menu', async ({page, request}) => {
  const [prLink] = await Promise.all([
    apiCreateMergeablePR(request, (repo) => apiCreateFiles(request, owner, repo, [{path: 'base.txt', content: 'base\n'}], {branch: 'main', newBranch: 'base'}), 'base'),
    login(page),
  ]);
  await page.goto(prLink);
  await page.getByRole('button', {name: 'Update branch options'}).click();
  await page.getByRole('menuitemradio', {name: /^Update with rebase/}).click();
  const [updateRequest] = await Promise.all([
    page.waitForRequest((req) => req.method() === 'POST' && new URL(req.url()).pathname === `${prLink}/update`),
    page.getByRole('button', {name: 'Rebase branch'}).click(),
  ]);
  expect(new URL(updateRequest.url()).searchParams.get('style')).toBe('rebase');
  await expect(page.getByText('Branch update was successful')).toBeVisible();
  await assertNoJsError(page);
});

test('work in progress keeps the merge style menu', async ({page}) => {
  await page.goto('/devtest/pull-merge-box', {waitUntil: 'commit'});
  const mergeBox = page.locator('.pull-merge-box', {hasText: 'This pull request is still a work in progress'});
  await mergeBox.getByRole('button', {name: 'Select merge style'}).click();
  await page.getByRole('menuitemradio', {name: /^Create squash commit/}).click();
  await expect(mergeBox.getByRole('button', {name: 'Create squash commit'})).toBeDisabled();
  await assertNoJsError(page);
});

test('branch deleted by a merge can be restored from the timeline', async ({page, request}) => {
  const [prLink] = await Promise.all([
    apiCreateMergeablePR(request),
    login(page),
  ]);
  expect((await request.post(`/api/v1/repos${prLink}/merge`, {headers: apiHeaders(), data: {Do: 'merge', delete_branch_after_merge: true}})).ok()).toBe(true);
  await page.goto(prLink);
  await page.getByRole('button', {name: 'Restore branch'}).click();
  await expect(page.getByText('Branch "feat" has been restored.')).toBeVisible();
  await assertNoJsError(page);
});

test('conflicts can be resolved in the browser with the keyboard', async ({page, request}) => {
  const repo = `e2e-conflicts-${randomString(8)}`;
  await apiCreateRepo(request, {name: repo});
  const lines = (first: string, last: string) => `${first}\n1\n2\n3\n4\n5\n6\n${last}\n`;
  await apiCreateFiles(request, owner, repo, [{path: 'plan.md', content: lines('feature start', 'feature end')}], {branch: 'main', newBranch: 'feature'});
  await apiCreateFiles(request, owner, repo, [{path: 'plan.md', content: lines('main start', 'main end')}]);
  const [index] = await Promise.all([apiCreatePR(request, owner, repo, 'feature', 'main', 'conflicting plan'), login(page)]);

  await page.setViewportSize({width: 390, height: 800});
  await page.goto(`/${owner}/${repo}/pulls/${index}`);
  await page.getByRole('link', {name: 'Resolve in the browser'}).click();
  const status = page.getByRole('status').filter({hasText: 'left'});
  await expect(status).toHaveText('2 conflicts left');
  await expect(page.getByRole('button', {name: 'Commit merge'})).toBeDisabled();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

  await page.getByRole('button', {name: 'Next conflict'}).press('Enter');
  const first = page.getByRole('group', {name: 'Conflict 1'});
  await expect(first.getByRole('button', {name: 'Keep feature'})).toBeFocused();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Enter'); // keep main
  await expect(page.getByRole('group', {name: 'Conflict 2'}).getByRole('button', {name: 'Keep feature'})).toBeFocused();
  await page.getByRole('button', {name: 'Undo in plan.md'}).click();
  await expect(status).toHaveText('2 conflicts left');
  await first.getByRole('button', {name: 'Keep main'}).press('Enter');
  await page.getByRole('group', {name: 'Conflict 2'}).getByRole('button', {name: 'Keep both', exact: true}).press('Enter');
  await expect(page.getByRole('button', {name: 'Commit merge'})).toBeFocused();
  await page.getByText('3', {exact: true}).last().click();
  await page.keyboard.press('End');
  await page.keyboard.type(' edited');
  await page.getByRole('button', {name: 'Commit merge'}).press('Enter');

  await expect(page.getByText('Conflicts resolved.')).toBeVisible();
  const content = await request.get(`/api/v1/repos/${owner}/${repo}/raw/plan.md?ref=feature`, {headers: apiHeaders()});
  expect(await content.text()).toBe('main start\n1\n2\n3 edited\n4\n5\n6\nfeature end\nmain end\n');
  await assertNoJsError(page);
});
