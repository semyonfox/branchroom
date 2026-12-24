import '../css/index.css';
import {initInbox} from './features/inbox.ts';
import {initInboxQueue} from './features/inbox-queue.ts';
import {initBranchroom} from './features/branchroom.ts';
import {followControlLink} from './features/palette-controls.ts';
import {forgetPages, rememberRepo} from './features/palette-pages.ts';
import {localUserSettings, paletteRecentKey} from './modules/user-settings.ts';

import {initDashboardRepoList} from './features/dashboard.ts';
import {initGlobalCopyToClipboardListener} from './modules/clipboard.ts';
import {initCopyContent} from './features/copycontent.ts';
import {initRepoGraphGit} from './features/repo-graph.ts';
import {initRepoHistory} from './features/repo-history.ts';
import {initHeatmap} from './features/heatmap.ts';
import {initRepoMigration} from './features/repo-migration.ts';
import {initRepoProjectsView} from './features/repo-projects.ts';
import {initTableSort} from './features/tablesort.ts';
import {initAdminUserListSearchForm} from './features/admin/users.ts';
import {initAdminConfigs} from './features/admin/config.ts';
import {initMarkupAnchors} from './markup/anchors.ts';
import {initNotificationCount} from './features/notification.ts';
import {initRepoIssueContentHistory} from './features/repo-issue-content.ts';
import {initStopwatch} from './features/stopwatch.ts';
import {initRepoFileSearch} from './features/repo-findfile.ts';
import {initMarkupContent} from './markup/content.ts';
import {initRepoFileView} from './features/file-view.ts';
import {initUserExternalLogins, initUserCheckAppUrl} from './features/user-auth.ts';
import {initRepoPullConflicts} from './features/repo-pull-conflicts.ts';
import {initRepoPullRequestReview, initRepoIssueFilterItemLabel} from './features/repo-issue.ts';
import {initRepoEllipsisButton, initCommitStatuses, initAvatarStackPopup, initCommitFileHistoryFollowRename} from './features/repo-commit.ts';
import {initRepoTopicBar} from './features/repo-home.ts';
import {initAdminCommon} from './features/admin/common.ts';
import {initRepoCodeView} from './features/repo-code.ts';
import {initSshKeyFormParser} from './features/sshkey-helper.ts';
import {initUserSettings} from './features/user-settings.ts';
import {initRepoActivityTopAuthorsChart} from './features/repo-common.ts';
import {initRepoMigrationStatusChecker} from './features/repo-migrate.ts';
import {initRepoDiffView} from './features/repo-diff.ts';
import {initOrgTeam} from './features/org-team.ts';
import {initUserAuthWebAuthn, initUserAuthWebAuthnRegister} from './features/user-auth-webauthn.ts';
import {initRepoReleaseNew} from './features/repo-release.ts';
import {initRepoEditor} from './features/repo-editor.ts';
import {initCompSearchUserBox} from './features/comp/SearchUserBox.ts';
import {initInstall} from './features/install.ts';
import {initCompWebHookEditor} from './features/comp/WebHookEditor.ts';
import {initCompLabelEdit} from './features/comp/LabelEdit.ts';
import {initRepoBranchButton} from './features/repo-branch.ts';
import {initSkipLink} from './features/skip-link.ts';
import {initRepoWiki} from './features/repo-wiki.ts';
import {initRepository, initBranchSelectorTabs} from './features/repo-legacy.ts';
import {initCaptcha} from './features/captcha.ts';
import {initRepositoryActions} from './features/repo-actions.ts';
import {initGlobalTooltips} from './modules/tippy.ts';
import {initRepoIssueList} from './features/repo-issue-list.ts';
import {initCommonIssueListQuickGoto} from './features/common-issue-list.ts';
import {initRepoContributors} from './features/contributors.ts';
import {initRepoCodeFrequency} from './features/code-frequency.ts';
import {initRepoRecentCommits} from './features/recent-commits.ts';
import {initRepoDiffCommitBranchesAndTags} from './features/repo-diff-commit.ts';
import {initGlobalSelectorObserver} from './modules/observer.ts';
import {initRepositorySearch} from './features/repo-search.ts';
import {initColorPickers} from './features/colorpicker.ts';
import {initAdminSelfCheck} from './features/admin/selfcheck.ts';
import {initOAuth2SettingsDisableCheckbox} from './features/oauth2-settings.ts';
import {initGlobalFetchAction} from './modules/fetch-action.ts';
import {initCommmPageComponents, initGlobalComponent, initGlobalDropdown, initGlobalInput} from './features/common-page.ts';
import {initGlobalButtonClickOnEnter, initGlobalButtons} from './features/common-button.ts';
import {initGlobalComboMarkdownEditor, initGlobalEnterQuickSubmit} from './features/common-form.ts';
import {initGlobalFormDirtyLeaveConfirm} from './modules/are-you-sure.ts';
import {callInitFunctions} from './modules/init.ts';
import {initRepoViewFileTree} from './features/repo-view-file-tree.ts';
import {initActionsPermissionsForm} from './features/common-actions-permissions.ts';
import {initRefIssueContextPopup} from './features/ref-issue.ts';
import {initGlobalShortcut} from './modules/shortcut.ts';
import {initProjectWorkflow} from './features/project-workflow.ts';
import {initDevtest} from './modules/devtest.ts';
import {initRepoWatch} from './features/repo-watch.ts';
import {initPackagesView} from './features/packages.ts';
import {initTaskManagement} from './features/task-shortcuts.ts';
import {initIssueTable} from './features/issue-table.ts';
import {initAsyncHashChangeListeners} from './modules/hashchange.ts';
import {initGlobalModal} from './modules/modal.ts';

const initStartTime = performance.now();
const initPerformanceTracer = callInitFunctions([
  initInbox,
  initInboxQueue,
  initTaskManagement,
  initIssueTable,
  initBranchroom,

  initGlobalModal,
  initGlobalComponent,
  initGlobalDropdown,
  initGlobalFetchAction,
  initGlobalTooltips,
  initGlobalButtonClickOnEnter,
  initGlobalButtons,
  initGlobalCopyToClipboardListener,
  initGlobalEnterQuickSubmit,
  initGlobalFormDirtyLeaveConfirm,
  initGlobalComboMarkdownEditor,
  initGlobalInput,
  initGlobalShortcut,

  initCommonIssueListQuickGoto,

  initCompSearchUserBox,
  initCompWebHookEditor,
  initCompLabelEdit,

  initInstall,

  initCommmPageComponents,

  initHeatmap,
  initMarkupAnchors,
  initMarkupContent,
  initRefIssueContextPopup,
  initSshKeyFormParser,
  initStopwatch,
  initTableSort,
  initRepoFileSearch,
  initCopyContent,
  initPackagesView,

  initAdminCommon,
  initAdminUserListSearchForm,
  initAdminConfigs,
  initAdminSelfCheck,

  initDashboardRepoList,

  initNotificationCount,

  initOrgTeam,

  initRepoActivityTopAuthorsChart,
  initRepoBranchButton,
  initSkipLink,
  initRepoCodeView,
  initBranchSelectorTabs,
  initRepoEllipsisButton,
  initCommitFileHistoryFollowRename,
  initRepoDiffCommitBranchesAndTags,
  initRepoEditor,
  initRepoGraphGit,
  initRepoHistory,
  initRepoIssueContentHistory,
  initRepoIssueList,
  initRepoIssueFilterItemLabel,
  initRepoMigration,
  initRepoMigrationStatusChecker,
  initRepoProjectsView,
  initRepoPullRequestReview,
  initRepoPullConflicts,
  initRepoReleaseNew,
  initRepoTopicBar,
  initRepoViewFileTree,
  initRepoWiki,
  initRepository,
  initRepositoryActions,
  initRepositorySearch,
  initRepoContributors,
  initRepoCodeFrequency,
  initRepoRecentCommits,
  initRepoWatch,

  initCommitStatuses,
  initAvatarStackPopup,
  initCaptcha,

  initUserCheckAppUrl,
  initUserExternalLogins,
  initUserAuthWebAuthn,
  initUserAuthWebAuthnRegister,
  initUserSettings,
  initRepoDiffView,
  initColorPickers,

  initOAuth2SettingsDisableCheckbox,

  initRepoFileView,
  initActionsPermissionsForm,
  initProjectWorkflow,

  initDevtest,
]);

// it must be the last one, then the "querySelectorAll" only needs to be executed once for global init functions.
initGlobalSelectorObserver(initPerformanceTracer);
if (initPerformanceTracer) initPerformanceTracer.printResults();

const initDur = performance.now() - initStartTime;
if (initDur > 500) {
  console.error(`slow init functions took ${initDur.toFixed(3)}ms`);
}

window.config.frontendInited = true;

// then init the async hash change handlers, then they can do async content loading by URL hash
// e.g.: expand hidden comments or load incomplete diff files
initAsyncHashChangeListeners();

if (window.location.hash.startsWith('#go=')) followControlLink();

const paletteTrigger = document.querySelector<HTMLFormElement>('#forge-palette-trigger');
if (paletteTrigger) {
  const triggerInput = paletteTrigger.querySelector<HTMLInputElement>('input')!;
  const openPalette = async () => {
    const {openCommandPalette} = await import('./features/command-palette.ts');
    openCommandPalette(triggerInput.value);
    triggerInput.value = '';
  };
  triggerInput.addEventListener('input', () => {
    openPalette();
  });
  paletteTrigger.addEventListener('click', (event) => {
    event.preventDefault();
    if (event.target === paletteTrigger.querySelector('kbd') && !event.isTrusted) return; // keep / as a focus shortcut
    openPalette();
  });
  paletteTrigger.addEventListener('submit', (event) => {
    event.preventDefault();
    openPalette();
  });
  document.addEventListener('keydown', (event) => {
    if (event.key.toLowerCase() === 'k' && (event.ctrlKey || event.metaKey) && !event.altKey && !event.isComposing) {
      event.preventDefault();
      triggerInput.focus(); // keeps what is typed while the palette loads
      openPalette();
    }
  }, {capture: true});
  const userID = document.querySelector<HTMLDialogElement>('#forge-palette')!.getAttribute('data-user-id');
  try {
    const previousUserKey = `forge-palette-user:${window.config.appSubUrl}`;
    const previousUserID = localUserSettings.getString(previousUserKey);
    localUserSettings.remove('forge-palette-recent'); // discard recents that predate account scoping
    if (previousUserID && previousUserID !== userID) {
      localUserSettings.remove(paletteRecentKey(previousUserID));
      localUserSettings.remove(previousUserKey);
    }
    if (userID) {
      const recentKey = paletteRecentKey(userID);
      localUserSettings.setString(previousUserKey, userID);
      document.addEventListener('click', (event) => {
        const {target} = event;
        if (target instanceof Element && target.closest('a')?.getAttribute('href') === `${window.config.appSubUrl}/user/logout`) {
          try {
            localUserSettings.remove(recentKey);
            forgetPages();
          } catch { /* storage can be disabled */ }
        }
      }, {capture: true});
      rememberRepo(document.querySelector<HTMLDialogElement>('#forge-palette')!, userID);
      const stored: unknown = JSON.parse(localUserSettings.getString(recentKey, '[]'));
      const pageURL = location.pathname + location.search;
      // same title means the same page to the reader, like / and /inbox
      const recent = Array.isArray(stored) ? stored.filter((item: unknown) =>
        typeof item === 'object' && item !== null && 'url' in item && typeof item.url === 'string' &&
        'label' in item && typeof item.label === 'string' && item.url.startsWith('/') &&
        !item.url.startsWith('//') && item.url !== pageURL && item.label !== document.title) : [];
      const visited = document.querySelector('.status-page-error') ? [] : [{url: pageURL, label: document.title}];
      localUserSettings.setString(recentKey, JSON.stringify([...visited, ...recent].slice(0, 8)));
    }
  } catch { /* storage can be disabled */ }
}
