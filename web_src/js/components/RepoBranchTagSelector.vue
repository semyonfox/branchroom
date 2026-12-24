<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch, type ShallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {isObject} from '../utils.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import {queryElemChildren} from '../utils/dom.ts';
import type {GitRefType} from '../types.ts';
import {trString} from '../modules/i18n.ts';

type ListItem = {
  selected: boolean;
  refShortName: string;
  refType: GitRefType;
  rssFeedLink: string;
};

type SelectedTab = 'branches' | 'tags';

type TabLoadingStates = Record<SelectedTab, '' | 'loading' | 'done' | 'error'>;

const props = defineProps<{
  elRoot: HTMLElement;
}>();

const elDropdown = useTemplateRef('elDropdown') as Readonly<ShallowRef<HTMLDivElement>>;
const elTrigger = useTemplateRef<HTMLButtonElement>('elTrigger');
const elCreateNewRefForm = useTemplateRef('elCreateNewRefForm') as Readonly<ShallowRef<HTMLFormElement>>;
const elScrollContainer = useTemplateRef('elScrollContainer') as Readonly<ShallowRef<HTMLDivElement>>;
const elSearchField = useTemplateRef('elSearchField') as Readonly<ShallowRef<HTMLInputElement>>;

const showTabBranches = props.elRoot.getAttribute('data-show-tab-branches') === 'true';

const allItems = shallowRef<ListItem[]>([]);
const selectedTab = shallowRef<SelectedTab>(showTabBranches ? 'branches' : 'tags');
const searchTerm = shallowRef('');
const menuVisible = shallowRef(false);
const activeItemIndex = shallowRef(-1);
const tabLoadingStates = shallowRef<TabLoadingStates>({branches: '', tags: ''});
const tabState = computed(() => tabLoadingStates.value[selectedTab.value]);

const textBranches = props.elRoot.getAttribute('data-text-branches')!;
const textTags = props.elRoot.getAttribute('data-text-tags')!;
const textFilterBranch = props.elRoot.getAttribute('data-text-filter-branch')!;
const textFilterTag = props.elRoot.getAttribute('data-text-filter-tag')!;
const textDefaultBranchLabel = props.elRoot.getAttribute('data-text-default-branch-label')!;
const textCreateTag = props.elRoot.getAttribute('data-text-create-tag')!;
const textCreateBranch = props.elRoot.getAttribute('data-text-create-branch')!;
const textCreateRefFrom = props.elRoot.getAttribute('data-text-create-ref-from')!;
const textAudience = props.elRoot.getAttribute('data-text-audience');
const textLoadError = props.elRoot.getAttribute('data-text-load-error')!;
const textRetry = props.elRoot.getAttribute('data-text-retry')!;
const textNoResults = props.elRoot.getAttribute('data-text-no-results')!;
const textViewAllBranches = props.elRoot.getAttribute('data-text-view-all-branches')!;
const textViewCommitGraph = props.elRoot.getAttribute('data-text-view-commit-graph')!;
const textViewAllTags = props.elRoot.getAttribute('data-text-view-all-tags')!;

const currentRepoDefaultBranch = props.elRoot.getAttribute('data-current-repo-default-branch')!;
const currentRepoLink = props.elRoot.getAttribute('data-current-repo-link')!;
const currentTreePath = props.elRoot.getAttribute('data-current-tree-path')!;
const currentRefType = shallowRef(props.elRoot.getAttribute('data-current-ref-type') as GitRefType);
const currentRefShortName = shallowRef(props.elRoot.getAttribute('data-current-ref-short-name')!);

const refLinkTemplate = props.elRoot.getAttribute('data-ref-link-template')!;
const refFormActionTemplate = props.elRoot.getAttribute('data-ref-form-action-template')!;
const dropdownFixedText = props.elRoot.getAttribute('data-dropdown-fixed-text')!;
const showTabTags = props.elRoot.getAttribute('data-show-tab-tags') === 'true';
const allowCreateNewRef = props.elRoot.getAttribute('data-allow-create-new-ref') === 'true';
const showViewAllRefsEntry = props.elRoot.getAttribute('data-show-view-all-refs-entry') === 'true';
const enableFeed = props.elRoot.getAttribute('data-enable-feed') === 'true';

const searchFieldPlaceholder = computed(() => selectedTab.value === 'branches' ? textFilterBranch : textFilterTag);

const filteredItems = computed<ListItem[]>(() => {
  const searchTermLower = searchTerm.value.toLowerCase();
  return allItems.value.filter((item: ListItem) => {
    const typeMatched = (selectedTab.value === 'branches' && item.refType === 'branch') || (selectedTab.value === 'tags' && item.refType === 'tag');
    if (!typeMatched) return false;
    if (!searchTerm.value) return true; // match all
    return item.refShortName.toLowerCase().includes(searchTermLower);
  });
});

const showCreateNewRef = computed(() => {
  if (!allowCreateNewRef || !searchTerm.value || tabState.value !== 'done') return false;
  return filteredItems.value.every((item) => item.refShortName !== searchTerm.value);
});

watch([searchTerm, selectedTab, menuVisible], () => {
  activeItemIndex.value = -1;
});

const showNoResults = computed(() => tabState.value === 'done' && !filteredItems.value.length && !showCreateNewRef.value);

const createNewRefFormActionUrl = computed(() => {
  return `${currentRepoLink}/branches/_new/${currentRefType.value}/${pathEscapeSegments(currentRefShortName.value)}`;
});

watch(menuVisible, (visible: boolean) => {
  if (!visible) return;
  focusSearchField();
  loadTabItems();
});

function onBodyClick(e: MouseEvent) {
  if (e.composedPath().includes(elDropdown.value)) return; // a clicked button can already be removed by its own handler
  if (menuVisible.value) menuVisible.value = false;
}

function onFocusOut(e: FocusEvent) {
  if (e.relatedTarget instanceof Node && !elDropdown.value.contains(e.relatedTarget)) menuVisible.value = false;
}

function closeMenu() {
  if (!menuVisible.value) return;
  menuVisible.value = false;
  elTrigger.value!.focus();
}

onMounted(() => {
  document.body.addEventListener('click', onBodyClick);
  if (refFormActionTemplate) {
    // if the selector is used in a form and needs to change the form action,
    // make a mock item and select it to update the form action
    const item: ListItem = {selected: true, refType: currentRefType.value, refShortName: currentRefShortName.value, rssFeedLink: ''};
    selectItem(item);
  }
});

onBeforeUnmount(() => { // template refs are null by onUnmounted
  document.body.removeEventListener('click', onBodyClick);
});

function selectItem(item: ListItem) {
  closeMenu();
  if (refFormActionTemplate) {
    currentRefType.value = item.refType;
    currentRefShortName.value = item.refShortName;
    elDropdown.value.closest('form')!.action = refFormActionTemplate
      .replace('{RepoLink}', () => currentRepoLink)
      .replace('{RefType}', () => pathEscapeSegments(item.refType))
      .replace('{RefShortName}', () => pathEscapeSegments(item.refShortName));
  } else {
    window.location.assign(refLinkTemplate
      .replace('{RepoLink}', () => currentRepoLink)
      .replace('{RefType}', () => pathEscapeSegments(item.refType))
      .replace('{RefShortName}', () => pathEscapeSegments(item.refShortName))
      .replace('/{TreePath}', () => currentTreePath ? `/${pathEscapeSegments(currentTreePath)}` : ''));
  }
}

function createNewRef() {
  elCreateNewRefForm.value?.submit();
}

function focusSearchField() {
  nextTick(() => {
    elSearchField.value.focus();
  });
}

function keydown(e: KeyboardEvent) {
  if (e.isComposing) return;
  if (e.key === 'Enter') {
    e.preventDefault();
    if (tabState.value === 'error') {
      loadTabItems();
      return;
    }
    if (tabState.value !== 'done') return;
    const index = activeItemIndex.value;
    if (index === filteredItems.value.length && showCreateNewRef.value) {
      createNewRef();
    } else if (index >= 0) {
      selectItem(filteredItems.value[index]);
    } else if (searchTerm.value && filteredItems.value.length) {
      selectItem(filteredItems.value.find((item) => item.refShortName === searchTerm.value) ?? filteredItems.value[0]);
    }
    return;
  }
  if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
    e.preventDefault();

    if (activeItemIndex.value === -1 && !searchTerm.value) {
      activeItemIndex.value = filteredItems.value.findIndex((item) => item.selected);
    }
    const nextIndex = e.key === 'ArrowDown' ? activeItemIndex.value + 1 : activeItemIndex.value - 1;
    if (nextIndex < 0) {
      return;
    }
    if (nextIndex + (showCreateNewRef.value ? 0 : 1) > filteredItems.value.length) {
      return;
    }
    activeItemIndex.value = nextIndex;
    queryElemChildren<HTMLElement>(elScrollContainer.value, '.item')[nextIndex].scrollIntoView({block: 'nearest'});
  }
}

function handleTabSwitch(tab: SelectedTab) {
  selectedTab.value = tab;
  focusSearchField();
  loadTabItems();
}

async function loadTabItems() {
  const tab = selectedTab.value;
  if (tabLoadingStates.value[tab] === 'loading' || tabLoadingStates.value[tab] === 'done') return;

  const refType = tab === 'branches' ? 'branch' : 'tag';
  tabLoadingStates.value = {...tabLoadingStates.value, [tab]: 'loading'};
  try {
    const resp = await GET(`${currentRepoLink}/${tab}/list`);
    if (!resp.ok) throw new Error(resp.statusText);
    const data: unknown = await resp.json();
    if (!isObject(data)) throw new Error('Invalid ref response');
    const results = data.results === null ? [] : data.results;
    if (!Array.isArray(results) || results.some((name) => typeof name !== 'string')) throw new Error('Invalid ref list');
    allItems.value = [...allItems.value, ...results.map((refShortName: string): ListItem => ({
      refType,
      refShortName,
      selected: refType === currentRefType.value && refShortName === currentRefShortName.value,
      rssFeedLink: `${currentRepoLink}/rss/${refType}/${pathEscapeSegments(refShortName)}`,
    }))];
    tabLoadingStates.value = {...tabLoadingStates.value, [tab]: 'done'};
  } catch {
    tabLoadingStates.value = {...tabLoadingStates.value, [tab]: 'error'};
  }
}
</script>
<template>
  <div class="ui dropdown custom branch-selector-dropdown" ref="elDropdown" @focusout="onFocusOut" @keydown.esc="closeMenu">
    <button type="button" ref="elTrigger" class="ui compact button branch-dropdown-button" :aria-expanded="menuVisible" @click="menuVisible = !menuVisible">
      <span class="flex-text-block gt-ellipsis">
        <template v-if="dropdownFixedText">{{ dropdownFixedText }}</template>
        <template v-else>
          <svg-icon v-if="currentRefType === 'tag'" name="octicon-tag"/>
          <svg-icon v-else-if="currentRefType === 'branch'" name="octicon-git-branch"/>
          <svg-icon v-else name="octicon-git-commit"/>
          <strong class="tw-inline-block gt-ellipsis">{{ currentRefShortName }}</strong>
        </template>
      </span>
      <svg-icon name="octicon-triangle-down" :size="14" class="dropdown icon"/>
    </button>
    <div class="menu transition" :class="{visible: menuVisible}" v-show="menuVisible" v-cloak>
      <div class="ui icon search input">
        <i class="icon"><svg-icon name="octicon-filter" :size="16"/></i>
        <input name="search" ref="elSearchField" autocomplete="off" v-model="searchTerm" @keydown="keydown($event)" :placeholder="searchFieldPlaceholder" :aria-label="searchFieldPlaceholder">
      </div>
      <div v-if="showTabBranches" class="branch-tag-tab">
        <button type="button" class="btn branch-tag-item" :aria-pressed="selectedTab === 'branches'" :class="{active: selectedTab === 'branches'}" @click="handleTabSwitch('branches')">
          <svg-icon name="octicon-git-branch" :size="16" class="tw-mr-1"/>{{ textBranches }}
        </button>
        <button v-if="showTabTags" type="button" class="btn branch-tag-item" :aria-pressed="selectedTab === 'tags'" :class="{active: selectedTab === 'tags'}" @click="handleTabSwitch('tags')">
          <svg-icon name="octicon-tag" :size="16" class="tw-mr-1"/>{{ textTags }}
        </button>
      </div>
      <div class="branch-tag-divider"/>
      <div class="scrolling menu flex-items-menu" ref="elScrollContainer" :aria-busy="tabState === 'loading'">
        <svg-icon name="octicon-rss" symbol-id="svg-symbol-octicon-rss"/>
        <div class="loading-indicator is-loading" v-if="tabState === 'loading'"/>
        <div v-for="(item, index) in filteredItems" :key="item.refShortName" class="item" :class="{selected: item.selected, active: activeItemIndex === index}" @click="selectItem(item)">
          <span class="tw-flex-1 gt-ellipsis">
            {{ item.refShortName }}
            <span class="ui label" v-if="item.refType === 'branch' && item.refShortName === currentRepoDefaultBranch">
              {{ textDefaultBranchLabel }}
            </span>
          </span>
          <a v-if="enableFeed && selectedTab === 'branches'" role="button" class="rss-icon" target="_blank" @click.stop :href="item.rssFeedLink">
            <!-- creating a lot of Vue component is pretty slow, so we use a static SVG here -->
            <svg width="14" height="14" class="svg octicon-rss"><use href="#svg-symbol-octicon-rss"/></svg>
          </a>
        </div>
        <template v-if="showCreateNewRef">
          <button type="button" class="btn item tw-flex-wrap tw-break-anywhere tw-text-left" :class="{active: activeItemIndex === filteredItems.length}" @click="createNewRef()">
            <span v-if="selectedTab === 'tags'">
              <svg-icon name="octicon-tag" class="tw-mr-1"/>
              <span v-text="trString(textCreateTag, searchTerm)"/>
            </span>
            <span v-else>
              <svg-icon name="octicon-git-branch" class="tw-mr-1"/>
              <span v-text="trString(textCreateBranch, searchTerm)"/>
            </span>
            <span class="tw-text-xs">{{ trString(textCreateRefFrom, currentRefShortName) }}</span>
            <span v-if="textAudience" class="tw-text-xs tw-basis-full">{{ textAudience }}</span>
          </button>
          <form ref="elCreateNewRefForm" method="post" :action="createNewRefFormActionUrl" hidden>
            <input type="hidden" name="new_branch_name" :value="searchTerm">
            <input type="hidden" name="create_tag" :value="String(selectedTab === 'tags')">
            <input type="hidden" name="current_path" :value="currentTreePath">
          </form>
        </template>
      </div>
      <div v-if="tabState === 'error'" class="message" role="alert">
        {{ textLoadError }} <button type="button" class="interact-link" @click="handleTabSwitch(selectedTab)">{{ textRetry }}</button>
      </div>
      <div class="message" v-else-if="showNoResults">
        {{ textNoResults }}
      </div>
      <template v-if="showViewAllRefsEntry">
        <div class="divider"/>
        <a v-if="selectedTab === 'branches'" class="item" :href="currentRepoLink + '/branches'">{{ textViewAllBranches }}</a>
        <a v-if="selectedTab === 'branches'" class="item" :href="currentRepoLink + '/graph'">{{ textViewCommitGraph }}</a>
        <a v-if="selectedTab === 'tags'" class="item" :href="currentRepoLink + '/tags'">{{ textViewAllTags }}</a>
      </template>
    </div>
  </div>
</template>
