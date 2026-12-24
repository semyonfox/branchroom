<script lang="ts" setup>
import {ref, computed, watch, nextTick, useTemplateRef, onMounted, onUnmounted} from 'vue';
import {generateElemId} from '../utils/dom.ts';
import {GET} from '../modules/fetch.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import SvgIcon from './SvgIcon.vue';
import {throttle} from '../utils/func.ts';
import type {RepoFilesFilter} from '../features/repo-findfile.ts';

const props = defineProps<{
  repoLink: string;
  currentRefNameSubURL: string;
  treeListUrl: string;
  noResultsText: string;
  errorText: string;
  loadingText: string;
  placeholder: string;
  filterFiles: RepoFilesFilter;
}>();

const refElemInput = useTemplateRef<HTMLInputElement>('searchInput');
const refElemPopup = useTemplateRef<HTMLDivElement>('searchPopup');
const listId = generateElemId('file-search-results-');

const searchQuery = ref('');
const allFiles = ref<string[]>([]);
const selectedIndex = ref(0);
const fileListState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle');

const showPopup = computed(() => searchQuery.value.length > 0);

const filteredFiles = computed(() => {
  if (!searchQuery.value) return [];
  return props.filterFiles(allFiles.value, searchQuery.value);
});

function applySearchQuery() {
  searchQuery.value = refElemInput.value!.value;
  selectedIndex.value = 0;
}

const throttledSearch = throttle(applySearchQuery, 300);

const handleSearchInput = () => {
  if (!refElemInput.value!.value) return clearSearch();
  loadFileListForSearch();
  throttledSearch();
};

const handleKeyDown = (e: KeyboardEvent) => {
  if (e.isComposing) return;

  if (e.key === 'Escape' || e.key === 'Tab') {
    clearSearch();
    if (e.key === 'Escape') refElemInput.value!.blur();
    return;
  }
  if (!['ArrowDown', 'ArrowUp', 'Enter'].includes(e.key)) return;
  // a quick Enter must use the current text even if the last keystroke is still queued
  if (searchQuery.value !== refElemInput.value!.value) {
    throttledSearch.cancel();
    applySearchQuery();
  }
  if (!searchQuery.value) return;
  if (fileListState.value === 'error' && e.key === 'Enter') {
    e.preventDefault();
    loadFileListForSearch();
    return;
  }
  if (!filteredFiles.value.length) return;

  const handleSelectedItem = (idx: number) => {
    selectedIndex.value = idx;
    nextTick(() => refElemPopup.value!.querySelector(`#${listId}-${idx}`)!.scrollIntoView({block: 'nearest', behavior: 'instant'}));
  };

  if (e.key === 'ArrowDown') {
    e.preventDefault();
    handleSelectedItem(Math.min(selectedIndex.value + 1, filteredFiles.value.length - 1));
  } else if (e.key === 'ArrowUp') {
    e.preventDefault();
    handleSelectedItem(Math.max(selectedIndex.value - 1, 0));
  } else if (e.key === 'Enter') {
    e.preventDefault();
    const selectedFile = filteredFiles.value[selectedIndex.value];
    if (selectedFile) {
      handleSearchResultClick(selectedFile.file);
    }
  }
};

function clearSearch() {
  throttledSearch.cancel();
  searchQuery.value = '';
  refElemInput.value!.value = '';
}

const handleClickOutside = (e: MouseEvent) => {
  if (!searchQuery.value) return;

  const target = e.target as HTMLElement;
  const clickInside = refElemInput.value!.contains(target) || refElemPopup.value!.contains(target);
  if (!clickInside) clearSearch();
};

async function loadFileListForSearch() {
  if (fileListState.value === 'ready' || fileListState.value === 'loading') return;

  fileListState.value = 'loading';
  try {
    const response = await GET(props.treeListUrl);
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const files: unknown = await response.json();
    if (!Array.isArray(files) || files.some((file) => typeof file !== 'string')) throw new Error('Invalid file list');
    allFiles.value = files;
    fileListState.value = 'ready';
  } catch {
    fileListState.value = 'error';
  }
}

function handleSearchResultClick(filePath: string) {
  clearSearch();
  window.location.assign(`${props.repoLink}/src/${props.currentRefNameSubURL}/${pathEscapeSegments(filePath)}`);
}

const updatePosition = () => {
  if (!showPopup.value) return;

  const rectInput = refElemInput.value!.getBoundingClientRect();
  const rectPopup = refElemPopup.value!.getBoundingClientRect();
  const docElem = document.documentElement;
  const style = refElemPopup.value!.style;
  style.top = `${docElem.scrollTop + rectInput.bottom + 4}px`;
  if (rectInput.x + rectPopup.width < docElem.clientWidth) {
    // enough space to align left with the input
    style.left = `${docElem.scrollLeft + rectInput.x}px`;
  } else {
    // no enough space, align right from the viewport right edge minus page margin
    const leftPos = docElem.scrollLeft + docElem.getBoundingClientRect().width - rectPopup.width;
    style.left = `calc(${leftPos}px - var(--page-margin-x))`;
  }
};

const resizeObserver = new ResizeObserver(updatePosition);

onMounted(() => {
  document.addEventListener('click', handleClickOutside);
  resizeObserver.observe(document.documentElement);
  resizeObserver.observe(refElemPopup.value!);
});

onUnmounted(() => {
  throttledSearch.cancel();
  document.removeEventListener('click', handleClickOutside);
  resizeObserver.disconnect();
});

// Position search results below the input
watch([searchQuery, filteredFiles], async () => {
  if (searchQuery.value) {
    await nextTick();
    updatePosition();
  }
});
</script>

<template>
  <div>
    <div class="ui small input global-shortcut-wrapper">
      <input
        ref="searchInput" :placeholder="placeholder" :aria-label="placeholder" autocomplete="off"
        role="combobox" aria-autocomplete="list" :aria-expanded="showPopup"
        :aria-controls="listId" :aria-activedescendant="filteredFiles.length ? `${listId}-${selectedIndex}` : undefined"
        @input="handleSearchInput" @keydown="handleKeyDown"
      >
      <kbd data-global-init="onGlobalShortcut" data-shortcut-keys="t">T</kbd>
    </div>

    <Teleport to="body">
      <div v-show="showPopup" ref="searchPopup" class="file-search-popup">
        <!-- always create the popup by v-show above to avoid null ref, only create the popup content if the popup should be displayed to save memory -->
        <div :id="listId" role="listbox" :aria-label="placeholder" class="file-search-results flex-items-block" tabindex="-1">
          <template v-if="showPopup">
            <div
              v-for="(result, idx) in filteredFiles" :id="`${listId}-${idx}`" :key="result.file"
              :class="['item', { 'selected': idx === selectedIndex }]"
              role="option" :aria-selected="idx === selectedIndex" @click="handleSearchResultClick(result.file)"
              @mouseenter="selectedIndex = idx" :title="result.file"
            >
              <SvgIcon name="octicon-file" class="file-icon"/>
              <span class="full-path">
                <span v-for="(part, index) in result.matchResult" :key="index">{{ part }}</span>
              </span>
            </div>
          </template>
        </div>
        <div v-if="showPopup && !filteredFiles.length" role="status" class="tw-p-4">
          {{ fileListState === 'loading' ? loadingText : fileListState === 'error' ? errorText : noResultsText }}
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.file-search-popup {
  position: absolute;
  background: var(--color-box-body);
  border: 1px solid var(--color-border);
  border-radius: var(--border-radius);
  width: max-content;
  max-width: min(calc(100vw - 40px), 600px);
}

.file-search-results {
  max-height: min(calc(100dvh - 20px), 300px);
  overflow-y: auto;
}

.file-search-results .item {
  align-items: flex-start;
  padding: 0.5rem 0.75rem;
  cursor: pointer;
  border-bottom: 1px solid var(--color-border);
}

.file-search-results .item:last-child {
  border-bottom: none;
}

.file-search-results .item:hover,
.file-search-results .item.selected {
  background-color: var(--color-hover);
}

.file-search-results .item .file-icon {
  flex-shrink: 0;
  margin-top: 0.125rem;
}

.file-search-results .item .full-path {
  flex: 1;
  overflow-wrap: anywhere;
}

.file-search-results .item .full-path :nth-child(even) {
  color: var(--color-red);
  font-weight: var(--font-weight-semibold);
}
</style>
