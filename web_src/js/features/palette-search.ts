export type PaletteText = {
  label: string;
  detail?: string;
  keywords?: string; // other words people use for it, never shown
  found?: boolean; // by the server, which also matches descriptions and comments the label doesn't show
  secondary?: boolean; // a row or button of another page, which comes after a page that fits as well
  near?: boolean; // on the page someone is looking at, so probably what they mean
};
export type Ranked<T> = {item: T, score: number};

// words that mean the same to someone searching. the first one stands for the group
const synonyms = [
  'issue bug ticket problem defect fault task',
  'pull pr prs mr merge review',
  'repository repo repositories project codebase',
  'ci actions action workflow pipeline build builds job',
  'password passwd pwd passphrase',
  'delete remove erase drop throw trash bin rid destroy',
  'edit change modify update adjust',
  'name rename called',
  'assign assignee assignees give',
  'lock stop close prevent',
  'reviewer reviewers review look approve',
  'full real',
  'reply replies replying answer comment comments conversation',
  'create new add make start',
  'login signin sign auth authentication session',
  'logout signout logoff',
  'settings setting preferences config configuration configure options setup',
  'theme dark light colour color style css look appearance',
  'people person user users member members contributor colleague teammate',
  'organisation organization org team group company',
  'secret secrets credential credentials env',
  'token pat apikey script',
  'documentation docs doc guide manual readme instructions howto help',
  'mail email emails',
  'notification notifications notif notifs notify alert alerts',
  'photo picture avatar image icon',
  'download get export save',
  'fail fails failing failed failure broken breaks error crash crashes crashed',
  'slow lag laggy performance speed sluggish',
  'empty blank missing nothing',
  'phone mobile android ios iphone tablet',
  'translate translation translations language languages locale',
  'database db sql postgres postgresql mysql schema migration',
  'deploy deployment release publish ship hosting install production',
  'test tests testing spec',
  'twice double duplicate duplicated repeated',
  'chart graph plot diagram',
  'time times timing clock',
  'license licence copyright legal',
  'spreadsheet excel csv xlsx table',
  'private hidden secretly confidential hide',
  'hook hooks webhook webhooks callback',
  'website site web homepage page',
  'library libraries dependency dependencies package packages npm',
  'docker container containers dockerfile compose',
  'date dates calendar day',
];
const fillers = new Set('a an and any are ask at away be by can do does for from get getting go how i in into is it less lots many much me my of on or other others our please put see set show so some somebody someone something that the their them these this to too use want was we what when where which who whole with you your'.split(' '));

const vague = new Set('add change check create edit find make manage new open use view'.split(' ')); // say less than the thing they are about

const meaning = new Map<string, Set<number>>();
for (const [group, words] of synonyms.entries()) {
  for (const word of words.split(' ')) {
    for (const form of [word, stem(word)]) {
      if (!meaning.has(form)) meaning.set(form, new Set());
      meaning.get(form)!.add(group);
    }
  }
}

function stem(word: string): string {
  if (word.length < 5) return word.length === 4 && word.endsWith('s') && !word.endsWith('ss') ? word.slice(0, -1) : word;
  return word.replace(/(?:ies|y)$/, 'i').replace(/(?:ations?|ers?|ings?|ed|es|s|e)$/, '');
}

export function searchWords(text: string): string[] {
  return text.normalize('NFD').replace(/\p{M}/gu, '').replace(/([\p{Ll}\d])(\p{Lu})/gu, '$1 $2').toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? [];
}

// one swap, one missing, one extra or one wrong letter counts as one typo
export function typos(a: string, b: string, limit: number): number {
  if (Math.abs(a.length - b.length) > limit) return limit + 1;
  let beforeLast: number[] = [];
  let last = Array.from({length: b.length + 1}, (_, i) => i);
  for (let i = 1; i <= a.length; i++) {
    const row = [i];
    for (let j = 1; j <= b.length; j++) {
      const cost = a[i - 1] === b[j - 1] ? 0 : 1;
      row[j] = Math.min(last[j] + 1, row[j - 1] + 1, last[j - 1] + cost);
      if (i > 1 && j > 1 && a[i - 1] === b[j - 2] && a[i - 2] === b[j - 1]) row[j] = Math.min(row[j], beforeLast[j - 2] + 1);
    }
    if (Math.min(...row) > limit) return limit + 1;
    beforeLast = last;
    last = row;
  }
  return last[b.length];
}

// 1 is the same word, 0 has nothing to do with it
function wordScore(query: string, word: string, spelt: boolean): number {
  const queryStem = stem(query), wordStem = stem(word);
  if (query === word || queryStem === wordStem) return 1;
  const groups = meaning.get(query) ?? meaning.get(queryStem);
  const wordGroups = groups && (meaning.get(word) ?? meaning.get(wordStem));
  const sameMeaning = wordGroups && [...groups].some((group) => wordGroups.has(group));
  if (sameMeaning && query.length < 4) return 0.95; // pr and ci are short for something, not the start of it
  if (word.startsWith(query)) return 0.7 + 0.2 * query.length / word.length;
  if (word.length > 3 && query.startsWith(word)) return 0.6;
  if (query.length > 2 && word.includes(query)) return 0.6;
  if (sameMeaning) return 0.7;
  if (spelt || query.length < 3 || /\d/.test(query)) return 0; // a number is meant exactly
  const limit = query.length > 7 ? 2 : 1;
  let count = typos(query, word, limit);
  if (count > limit && queryStem.length > 3 && typos(queryStem, wordStem, 1) === 1) count = 1;
  if (count <= limit) return query.length === 3 ? 0.35 : 0.75 - 0.1 * count;
  // the end of the word may not be typed yet
  return word.length > query.length && query.length > 4 && typos(query, word.slice(0, query.length), 1) <= 1 ? 0.5 : 0;
}

type Prepared = {label: string, length: number, words: Map<string, number>};
const prepared = new WeakMap<PaletteText, Prepared>();

function prepare(item: PaletteText): Prepared {
  let result = prepared.get(item);
  if (result) return result;
  const words = new Map<string, number>();
  for (const [text, weight] of [[item.label, 1], [item.keywords, 0.9], [item.detail, 0.55]] as const) {
    for (const word of text ? searchWords(text) : []) if (!words.has(word)) words.set(word, weight);
  }
  result = {label: item.label.toLowerCase(), length: searchWords(item.label).length, words};
  prepared.set(item, result);
  return result;
}

// "read me" and "sign in" are written as one word too
function joinWords(words: string[], items: PaletteText[]): string[] {
  const joined: string[] = [];
  for (let i = 0; i < words.length; i++) {
    const both = words[i] + (words[i + 1] ?? '');
    if (both !== words[i] && (meaning.has(both) || items.some((item) => prepare(item).words.has(both)))) {
      joined.push(both);
      i++;
    } else {
      joined.push(words[i]);
    }
  }
  return joined;
}

// everything that fits the query, best first. when nothing fits, closest has the nearest items instead
export function searchPalette<T extends PaletteText>(items: T[], query: string): {matches: Ranked<T>[], closest: Ranked<T>[]} {
  const text = query.trim().toLowerCase();
  const all = joinWords(searchWords(query), items);
  const useful = all.filter((word) => !fillers.has(word));
  const words = [...new Set(useful.length ? useful : all)];
  if (!words.length) return {matches: text ? [] : items.map((item) => ({item, score: 0})), closest: []};

  const spelt = words.map((word) => meaning.has(word) || items.some((item) => prepare(item).words.has(word)));
  const memo = words.map(() => new Map<string, number>());
  const scores = items.map((item) => {
    const {words: itemWords} = prepare(item);
    return words.map((word, i) => {
      let best = 0;
      for (const [itemWord, weight] of itemWords) {
        let score = memo[i].get(itemWord);
        if (score === undefined) memo[i].set(itemWord, score = wordScore(word, itemWord, spelt[i]));
        best = Math.max(best, score * weight);
      }
      return best;
    });
  });
  // a word that fits few items says more about what is meant than one that fits many
  const weights = words.map((word, i) => (Math.log(1 + items.length / (1 + scores.filter((score) => score[i] > 0.5).length)) + 0.1) * (vague.has(word) ? 0.25 : 1));
  const total = weights.reduce((sum, weight) => sum + weight, 0);
  const ranked = items.map((item, index) => {
    const {label, length, words: itemWords} = prepare(item);
    const fit = scores[index].reduce((sum, value, i) => sum + value * weights[i], 0) / total;
    let score = fit;
    if (label === text) score += item.secondary ? 0.2 : 1; // "Label" on a settings page is rarely what is meant
    else if (label.startsWith(text)) score += 0.05 + 0.1 * text.length / label.length; // "merge" says little about a sentence that starts with it
    else if (label.includes(text)) score += 0.07;
    if (words.every((word) => itemWords.get(word) === 1)) score += 0.1; // all of it is in the name, not in other words for it
    score -= Math.min(length, 20) / 1000; // of two equal matches the shorter name is meant
    if (item.secondary) score -= 0.12;
    if (item.near && fit >= 0.5) score += 0.25;
    if (item.found) score = Math.max(score, 0.5);
    return {item, score, fit, index};
  }).sort((a, b) => b.score - a.score || a.index - b.index);
  const best = ranked[0]?.fit ?? 0;
  const matches = ranked.filter(({score}) => score >= 0.5 && score >= best * 0.6);
  return {matches, closest: matches.length ? [] : ranked.filter(({score}) => score > 0.1).slice(0, 5)};
}
